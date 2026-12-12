package cryptex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	coreart "github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
)

const (
	sealedCacheSchema     = "sealed-cryptex-cache-v2"
	maxSealedCacheEntries = 2
)

type sealedCacheMeta struct {
	Schema     string            `json:"schema"`
	Key        string            `json:"key"`
	Created    string            `json:"created"`
	OSSHA256   string            `json:"os_sha256"`
	AppSHA256  string            `json:"app_sha256"`
	CountsJSON string            `json:"counts_json"`
	AppJSON    string            `json:"app_json"`
	FoldJSON   string            `json:"fold_record_json"`
	Roots      []string          `json:"roots"`
	Images     []string          `json:"images"`
	Providers  map[string]string `json:"providers"`
}

// auditSystemView verifies and hashes every "system"-view file listed in the cache rebuild source inventory,
// without needing the OS cryptex DMGs mounted.
func auditSystemView(ctx context.Context, inventory *pyjson.Object, system string) (map[string]string, error) {
	sysReal, err := filepath.EvalSymlinks(system)
	if err != nil {
		return nil, err
	}
	type auditItem struct {
		logical, path  string
		size           int64
		sha256, codeID string
		sameSize       bool
	}
	seen := map[string]bool{}
	var items []auditItem
	for _, v := range inventory.List("files") {
		row, _ := v.(*pyjson.Object)
		if row == nil {
			return nil, halt(4, "invalid cache source inventory")
		}
		if row.Str("view") != "system" {
			continue
		}
		logical := row.Str("path")
		if !strings.HasPrefix(logical, "/") || slices.Contains(strings.Split(logical, "/"), "..") {
			return nil, halt(4, "invalid cache source inventory")
		}
		if seen[logical] {
			return nil, halt(4, "duplicate cache source inventory entry")
		}
		seen[logical] = true
		p, err := filepath.EvalSymlinks(filepath.Join(sysReal, strings.TrimLeft(logical, "/")))
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if p != sysReal && !strings.HasPrefix(p, sysReal+"/") || !st.Mode().IsRegular() {
			return nil, halt(4, "cache source escapes target view: %s", logical)
		}
		size, _ := row.Int("size")
		items = append(items, auditItem{
			logical:  logical,
			path:     p,
			size:     size,
			sha256:   row.Str("sha256"),
			codeID:   row.Str("code_identity"),
			sameSize: st.Size() == size,
		})
	}
	if len(items) == 0 {
		return nil, halt(4, "empty system cache source inventory")
	}
	sums := make([]string, len(items))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
	for i, it := range items {
		g.Go(func() error {
			sum, err := work.HashFile(gctx, nil, it.path, nil)
			if err != nil {
				return err
			}
			sums[i] = sum
			same := it.sameSize && sum == it.sha256
			if !same {
				ok := false
				if it.codeID != "" {
					data, err := os.ReadFile(it.path)
					if err != nil {
						return err
					}
					got, err := CodeIdentity(data)
					ok = err == nil && got == it.codeID
				}
				if !ok {
					return halt(4, "cache source differs from the verified build: %s", it.logical)
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(items))
	for i, it := range items {
		out[it.logical] = sums[i]
	}
	return out, nil
}

// sealedCacheKey derives a strict content-addressed key covering every kit input,
// normalized model-gate setting (never raw target model/metadata), contributing
// producer implementation stamps, native helper digests, cache spec, reviewed
// provider list, and live System source file digests. Returns "" to disable reuse
// if contributing implementation stamps or helper digests are missing/invalid.
func (s *Step) sealedCacheKey(c *rebuild, sysAudited map[string]string) string {
	if len(s.ProducerStamps) == 0 || len(c.digests) == 0 {
		return ""
	}
	impls := pyjson.New()
	for _, op := range slices.Sorted(mapKeys(s.ProducerStamps)) {
		d := coreart.Digest(s.ProducerStamps[op])
		if !d.Valid() {
			return ""
		}
		impls.Set(op, string(d))
	}
	modelGate := ""
	if m, r, ok, err := s.Target.NormalizedModelGate(); err != nil {
		return ""
	} else if ok {
		modelGate = m + "->" + r
	}
	assets := pyjson.New()
	for _, role := range slices.Sorted(mapKeys(c.digests)) {
		assets.Set(role, c.digests[role])
	}
	sysObj := pyjson.New()
	for _, p := range slices.Sorted(mapKeys(sysAudited)) {
		sysObj.Set(p, sysAudited[p])
	}
	toAny := func(ss []string) []any {
		a := make([]any, len(ss))
		for i, x := range ss {
			a[i] = x
		}
		return a
	}
	keyObj := pyjson.New().
		Set("schema", sealedCacheSchema).
		Set("kit_inputs_digest", s.KitInputsDigest).
		Set("producer_identities", impls).
		Set("model_gate", modelGate).
		Set("cache_config_sha256", work.SHA256(c.text)).
		Set("cache_inventory_sha256", work.SHA256(pyjson.Dumps(c.inventory, -1, true))).
		Set("cache_digests", assets).
		Set("reviewed_required", toAny(c.reviewed.required)).
		Set("reviewed_companions", toAny(c.reviewed.companions)).
		Set("reviewed_not_loaded", toAny(c.reviewed.notLoaded)).
		Set("system_sources", sysObj)
	return work.SHA256(pyjson.Dumps(keyObj, -1, true))
}

func sealedCacheEntryDir(dir, key string) string {
	return filepath.Join(dir, "cryptex-"+key[:24])
}

type sealedCacheRestored struct {
	counts   *pyjson.Object
	app      any
	f        *family
	manifest []byte
}

// tryRestoreSealedCache attempts to restore pre-built, sealed os.dmg + app.dmg from s.SealedCacheDir
// and runs the full sealedFamily + provider + stillLoaded verification before returning hit=true.
func (s *Step) tryRestoreSealedCache(ctx context.Context, rep *work.Report, c *rebuild, key string, sysAudited map[string]string, osWork, appWork, mounts string) (*sealedCacheRestored, bool, error) {
	entryDir := sealedCacheEntryDir(s.SealedCacheDir, key)
	rawMeta, err := os.ReadFile(filepath.Join(entryDir, "meta.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, nil
	}
	var meta sealedCacheMeta
	if err := json.Unmarshal(rawMeta, &meta); err != nil || meta.Schema != sealedCacheSchema || meta.Key != key || meta.OSSHA256 == "" || meta.AppSHA256 == "" {
		s.say("sealed-cryptex cache: ignoring malformed entry (%s)", key[:12])
		return nil, false, nil
	}
	countsVal, err := pyjson.Decode([]byte(meta.CountsJSON))
	countsObj, okCounts := countsVal.(*pyjson.Object)
	if err != nil || !okCounts {
		return nil, false, nil
	}
	appVal, err := pyjson.Decode([]byte(meta.AppJSON))
	if err != nil {
		return nil, false, nil
	}
	foldVal, err := pyjson.Decode([]byte(meta.FoldJSON))
	foldObj, okFold := foldVal.(*pyjson.Object)
	if err != nil || !okFold {
		return nil, false, nil
	}

	// Verify roots, live System providers, and stillLoaded gate BEFORE copying images.
	if err := checkRoots(meta.Roots, c.reviewed); err != nil {
		s.say("sealed-cryptex cache: roots check failed (%v); rebuilding", err)
		return nil, false, nil
	}
	art := &artifact{roots: meta.Roots, providers: meta.Providers}
	providers, err := checkProviders(ctx, s.System, art, sysAudited)
	if err != nil {
		s.say("sealed-cryptex cache: provider check failed (%v); rebuilding", err)
		return nil, false, nil
	}
	if _, left := stillLoaded(s.System, meta.Images, c.reviewed.notLoaded, meta.Roots); len(left) > 0 {
		s.say("sealed-cryptex cache: stillLoaded check failed; rebuilding")
		return nil, false, nil
	}
	foldObj.Set("providers", providers)

	// Copy sealed os.dmg and app.dmg concurrently and verify their full SHA-256 digests on the fly.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		sum, _, err := copyFile(gctx, rep, filepath.Join(entryDir, "os.dmg"), osWork)
		if err != nil {
			return err
		}
		if sum != meta.OSSHA256 {
			return fmt.Errorf("cached os.dmg sha256 mismatch")
		}
		return nil
	})
	g.Go(func() error {
		sum, _, err := copyFile(gctx, rep, filepath.Join(entryDir, "app.dmg"), appWork)
		if err != nil {
			return err
		}
		if sum != meta.AppSHA256 {
			return fmt.Errorf("cached app.dmg sha256 mismatch")
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		s.say("sealed-cryptex cache: copy/verify failed (%v); rebuilding", err)
		_ = s.remove(ctx, osWork)
		_ = s.remove(ctx, appWork)
		return nil, false, nil
	}

	// Full sealed-image verification: mount sealed osWork and verify every dyld cache file against release spec.
	manifest, err := s.sealedFamily(ctx, osWork, mounts, c.text)
	if err != nil {
		s.say("sealed-cryptex cache: sealedFamily verify failed (%v); rebuilding", err)
		_ = s.remove(ctx, osWork)
		_ = s.remove(ctx, appWork)
		return nil, false, nil
	}
	s.say("sealed-cryptex cache HIT (%s): verified sealed OS + App cryptexes restored", key[:12])
	return &sealedCacheRestored{
		counts: countsObj,
		app:    appVal,
		f: &family{
			rebuilt: art,
			images:  meta.Images,
			record:  foldObj,
		},
		manifest: manifest,
	}, true, nil
}

// saveSealedCache copies freshly built, verified osWork and appWork into s.SealedCacheDir atomically.
// Errors are non-fatal (logged only) so a cache storage issue never fails a valid build.
func (s *Step) saveSealedCache(ctx context.Context, key, osWork, appWork string, counts *pyjson.Object, app any, f *family) {
	if s.SealedCacheDir == "" || key == "" || f == nil || f.rebuilt == nil || f.record == nil {
		return
	}
	if err := os.MkdirAll(s.SealedCacheDir, 0o755); err != nil {
		s.say("sealed-cryptex cache: skipped saving entry: %v", err)
		return
	}
	finalDir := sealedCacheEntryDir(s.SealedCacheDir, key)
	if _, err := os.Stat(filepath.Join(finalDir, "meta.json")); err == nil {
		return
	}
	tmpDir, err := os.MkdirTemp(s.SealedCacheDir, ".cryptex-tmp-")
	if err != nil {
		s.say("sealed-cryptex cache: skipped saving entry: %v", err)
		return
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	var osSHA, appSHA string
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		sum, _, err := copyFile(gctx, nil, osWork, filepath.Join(tmpDir, "os.dmg"))
		osSHA = sum
		return err
	})
	g.Go(func() error {
		sum, _, err := copyFile(gctx, nil, appWork, filepath.Join(tmpDir, "app.dmg"))
		appSHA = sum
		return err
	})
	if err := g.Wait(); err != nil {
		s.say("sealed-cryptex cache: skipped saving entry: %v", err)
		return
	}
	meta := sealedCacheMeta{
		Schema:     sealedCacheSchema,
		Key:        key,
		Created:    s.now().UTC().Format(time.RFC3339),
		OSSHA256:   osSHA,
		AppSHA256:  appSHA,
		CountsJSON: string(pyjson.Dumps(counts, -1, false)),
		AppJSON:    string(pyjson.Dumps(app, -1, false)),
		FoldJSON:   string(pyjson.Dumps(f.record, -1, false)),
		Roots:      f.rebuilt.roots,
		Images:     f.images,
		Providers:  f.rebuilt.providers,
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		s.say("sealed-cryptex cache: skipped saving entry: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "meta.json"), append(raw, '\n'), 0o644); err != nil {
		s.say("sealed-cryptex cache: skipped saving entry: %v", err)
		return
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		if _, statErr := os.Stat(filepath.Join(finalDir, "meta.json")); statErr == nil {
			return
		}
		s.say("sealed-cryptex cache: skipped saving entry: %v", err)
		return
	}
	ok = true
	pruneSealedCache(s.SealedCacheDir, filepath.Base(finalDir), maxSealedCacheEntries)
	s.say("sealed-cryptex cache SAVED (%s)", key[:12])
}

func pruneSealedCache(cacheDir, keepName string, keep int) {
	if keep < 1 {
		keep = 1
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return
	}
	type item struct {
		name string
		mod  time.Time
	}
	var dirs []item
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "cryptex-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dirs = append(dirs, item{name: e.Name(), mod: info.ModTime()})
	}
	if len(dirs) <= keep {
		return
	}
	slices.SortFunc(dirs, func(a, b item) int {
		if a.name == keepName {
			return -1
		}
		if b.name == keepName {
			return 1
		}
		return cmp.Compare(b.mod.UnixNano(), a.mod.UnixNano())
	})
	for _, d := range dirs[keep:] {
		_ = os.RemoveAll(filepath.Join(cacheDir, d.name))
	}
}
