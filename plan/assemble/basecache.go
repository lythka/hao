package assemble

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/plan/kit/files"
)

const (
	baseCacheSchema     = "base-image-cache-v4"
	maxBaseCacheEntries = 2
)

// baseCacheResumeLayer is the index of "recipes" (layer 6): everything before it (layout..hardware) is
// captured in the cached post-hardware base image.
var baseCacheResumeLayer = slices.IndexFunc(Layers, func(l Layer) bool { return l.Name == "recipes" })

// cloneBaseImage clones a raw disk image file using APFS copy-on-write clonefile. Overridable in tests.
var cloneBaseImage = func(src, dst string) error {
	return unix.Clonefile(src, dst, 0)
}

type baseCacheMeta struct {
	Schema    string `json:"schema"`
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
	Name      string `json:"name"`
	Created   string `json:"created"`
}

// kitRelPrefix maps a rendered path back to its relative path inside the staged kit (matching kit-files.jsonl).
// Staging.Stage copies kit/{assembly-source,hooks,post} to local/{source,hooks,post}.
func kitRelPrefix(raw, kitDir, localDir string) (string, bool) {
	if raw == "" || kitDir == "" {
		return "", false
	}
	clean := filepath.Clean(raw)
	kitClean := filepath.Clean(kitDir)
	localClean := ""
	if localDir != "" {
		localClean = filepath.Clean(localDir)
	}
	try := func(p, k, l string) (string, bool) {
		if rest, ok := strings.CutPrefix(p, k+"/"); ok && rest != "" {
			return filepath.ToSlash(rest), true
		}
		if l != "" {
			if rest, ok := strings.CutPrefix(p, l+"/"); ok && rest != "" {
				slash := filepath.ToSlash(rest)
				if tail, ok := strings.CutPrefix(slash, "source/"); ok {
					return "assembly-source/" + tail, true
				}
				if slash == "source" {
					return "assembly-source", true
				}
				if strings.HasPrefix(slash, "hooks/") || slash == "hooks" ||
					strings.HasPrefix(slash, "post/") || slash == "post" {
					return slash, true
				}
			}
		}
		return "", false
	}
	if rel, ok := try(clean, kitClean, localClean); ok {
		return rel, true
	}
	// Resolve symlinks (e.g. /var vs /private/var or spaces-in-path local symlink) and retry.
	pReal, _ := filepath.EvalSymlinks(clean)
	kReal, _ := filepath.EvalSymlinks(kitClean)
	lReal := ""
	if localClean != "" {
		lReal, _ = filepath.EvalSymlinks(localClean)
	}
	if pReal != "" && kReal != "" {
		return try(pReal, kReal, lReal)
	}
	return "", false
}

// baseCacheKey returns the content-addressed SHA-256 key for the post-hardware base image, or "" if
// the build has no kit manifest or any base-layer input lives outside kit-files.jsonl.
func (a *assembler) baseCacheKey() (string, error) {
	c := a.config
	if c.kitDir == "" {
		return "", nil
	}
	listPath := filepath.Join(c.kitDir, files.ListName)
	f, err := os.Open(listPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer f.Close()

	localDir := ""
	if c.Work != "" {
		localDir = filepath.Dir(filepath.Clean(c.Work))
	}
	type inputRef struct {
		role string
		path string
	}
	var refs []inputRef
	if c.Payload != "" {
		refs = append(refs, inputRef{"payload", filepath.Join(c.Payload, "filesystem.dmg")})
	}
	if c.CopyInventory != "" {
		refs = append(refs, inputRef{"copy_inventory", c.CopyInventory})
	}
	if c.FL != "" {
		refs = append(refs, inputRef{"fl", c.FL})
	}
	if c.Kernel != "" {
		refs = append(refs, inputRef{"kernel", c.Kernel})
	}
	if c.KDK != "" {
		refs = append(refs, inputRef{"kdk", c.KDK})
	}
	if c.ESP != "" {
		refs = append(refs, inputRef{"esp", c.ESP})
	}
	// Only the donor roles actually installed during layers 0..5 (golden-finalize, boot-and-esp).
	for _, role := range []string{"boot", "extensions", "native", "recovery"} {
		if p := c.Donors[role]; p != "" {
			refs = append(refs, inputRef{"donor:" + role, p})
		}
	}
	if c.Hardware != nil && c.Hardware.Artifact != "" {
		refs = append(refs, inputRef{"hardware", c.Hardware.Artifact})
	}
	if len(refs) == 0 {
		return "", nil
	}

	type prefixRef struct {
		role   string
		prefix string
	}
	prefixes := make([]prefixRef, 0, len(refs))
	matched := make([]bool, len(refs))
	for _, r := range refs {
		rel, ok := kitRelPrefix(r.path, c.kitDir, localDir)
		if !ok {
			return "", nil
		}
		prefixes = append(prefixes, prefixRef{role: r.role, prefix: rel})
	}

	h := sha256.New()
	writeKV := func(k, v string) {
		_, _ = io.WriteString(h, k)
		_, _ = io.WriteString(h, "=")
		_, _ = io.WriteString(h, v)
		_, _ = io.WriteString(h, "\n")
	}
	writeKV("schema", baseCacheSchema)
	writeKV("copy_image_sha256", c.CopySHA256)
	writeKV("size_bytes", strconv.FormatInt(c.SizeBytes, 10))
	writeKV("name", c.Name)
	writeKV("finish_firmlinks", strconv.FormatBool(slices.Contains(a.finish, "firmlinks")))
	writeKV("has_hardware", strconv.FormatBool(c.Hardware != nil))

	// Include implementation identities for every producer that contributes to layers 0..5.
	// Disable reuse if any contributing producer's build-time stamp is missing or invalid.
	var contribOps []string
	for _, role := range []string{"boot", "extensions", "native", "recovery"} {
		if c.Donors[role] != "" {
			contribOps = append(contribOps, producer.OpTahoeInstall)
			break
		}
	}
	if c.KDK != "" {
		contribOps = append(contribOps, producer.OpHardwareIntelKDK)
	}
	if c.Hardware != nil && c.Hardware.Artifact != "" {
		contribOps = append(contribOps, producer.OpHardwareApply)
	}
	if c.ESP != "" {
		contribOps = append(contribOps, producer.OpOpenCoreEarlyKexts)
	}
	slices.Sort(contribOps)
	contribOps = slices.Compact(contribOps)
	for _, op := range contribOps {
		d, ok := producer.Default().Identity(op)
		if !ok || !d.Valid() {
			return "", nil
		}
		writeKV("impl:"+op, string(d))
	}
	volgroupPath := c.VolGroup
	if volgroupPath == "" && a.build != nil {
		volgroupPath = a.build.VolGroup
	}
	if volgroupPath != "" {
		if st, err := os.Stat(volgroupPath); err == nil && st.Mode().IsRegular() {
			sum, err := work.HashFile(context.Background(), nil, volgroupPath, nil)
			if err != nil {
				return "", err
			}
			writeKV("helper:volgroup", sum)
		}
	}
	for _, p := range prefixes {
		writeKV("input:"+p.role, p.prefix)
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ent files.File
		if err := json.Unmarshal([]byte(line), &ent); err != nil {
			return "", fmt.Errorf("parse %s: %w", files.ListName, err)
		}
		hit := false
		for i, p := range prefixes {
			if ent.Path == p.prefix || strings.HasPrefix(ent.Path, p.prefix+"/") {
				matched[i] = true
				hit = true
			}
		}
		if hit {
			_, _ = io.WriteString(h, ent.Path)
			_, _ = io.WriteString(h, "\x00")
			_, _ = io.WriteString(h, ent.Kind)
			_, _ = io.WriteString(h, "\x00")
			_, _ = io.WriteString(h, strconv.FormatUint(uint64(ent.Mode), 8))
			_, _ = io.WriteString(h, "\x00")
			_, _ = io.WriteString(h, ent.Link)
			_, _ = io.WriteString(h, "\x00")
			_, _ = io.WriteString(h, ent.SHA256)
			_, _ = io.WriteString(h, "\n")
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	for _, ok := range matched {
		if !ok {
			// A base input had no entries in kit-files.jsonl: refuse to cache rather than risk a stale hit.
			return "", nil
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func baseCacheEntryDir(cacheDir, key string) string {
	return filepath.Join(cacheDir, "base-"+key)
}

func isNoCloneErr(err error) bool {
	return errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP)
}

// restoreBaseCache clones a matching cached post-hardware base image into a.config.Image and adopts its volumes.
// On cache miss, cross-volume clone refusal, or unreadable entry it leaves no partial state and returns (false, nil)
// so the caller runs a normal cold build.
func (a *assembler) restoreBaseCache(ctx context.Context, key string) (bool, error) {
	entryDir := baseCacheEntryDir(a.build.BaseCacheDir, key)
	rawMeta, err := os.ReadFile(filepath.Join(entryDir, "meta.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		a.cmd.say("base-image cache: ignoring unreadable entry: " + err.Error())
		return false, nil
	}
	var meta baseCacheMeta
	if err := json.Unmarshal(rawMeta, &meta); err != nil || meta.Schema != baseCacheSchema || meta.Key != key || meta.SizeBytes != a.config.SizeBytes {
		a.cmd.say("base-image cache: metadata mismatch, rebuilding base image")
		return false, nil
	}
	cachedImg := filepath.Join(entryDir, "target.img")
	st, err := os.Lstat(cachedImg)
	if err != nil || !st.Mode().IsRegular() || st.Size() != a.config.SizeBytes {
		a.cmd.say("base-image cache: incomplete image file, rebuilding base image")
		return false, nil
	}
	required := []string{"uuids.env", "set-id.json"}
	if slices.Contains(a.finish, "firmlinks") {
		required = append(required, firmlinksFile)
	}
	for _, name := range required {
		if fi, err := os.Lstat(filepath.Join(entryDir, name)); err != nil || !fi.Mode().IsRegular() {
			a.cmd.say("base-image cache: missing " + name + ", rebuilding base image")
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(a.config.Image), 0o755); err != nil {
		return false, err
	}
	if err := cloneBaseImage(cachedImg, a.config.Image); err != nil {
		if isNoCloneErr(err) {
			a.cmd.say("base-image cache: clonefile unavailable across volumes, running cold build")
			return false, nil
		}
		a.cmd.say("base-image cache: clone failed (" + err.Error() + "), running cold build")
		return false, nil
	}
	if err := a.adoptFromDir(ctx, entryDir, false); err != nil {
		// Roll back cleanly so the cold build starts from a pristine state.
		_ = a.close(context.WithoutCancel(ctx))
		_ = os.Remove(a.config.Image)
		for _, name := range []string{"uuids.env", "set-id.json", firmlinksFile} {
			_ = os.Remove(filepath.Join(a.work, name))
		}
		clear(a.devices)
		a.deviceOrder = nil
		clear(a.uuids)
		a.container = ""
		a.group = ""
		a.cmd.say("base-image cache: adopt failed (" + err.Error() + "), falling back to cold build")
		return false, nil
	}
	// Mark layers 0..5 (layout..hardware) reused in build.json and in the work.Run plan.
	now := float64(a.build.now().UnixNano()) / 1e9
	for _, l := range Layers[:baseCacheResumeLayer] {
		row := pyjson.New().Set("name", l.Name).Set("started", now).Set("seconds", 0.0).
			Set("complete", true).Set("reused", true).Set("base_cache", key[:12])
		a.stepMu.Lock()
		a.steps = append(a.steps, row)
		a.stepMu.Unlock()
		if err := a.run.Step(work.StepID(l.Name), func(_ context.Context, rep *work.Report) error {
			rep.Keep()
			return nil
		}); err != nil {
			return false, err
		}
	}
	a.cmd.say(fmt.Sprintf("base-image cache HIT (%s): cloned post-hardware image, skipping layout..hardware", key[:12]))
	return true, nil
}

// saveBaseCache cleanly unmounts and detaches a.config.Image after hardware completes, clones the
// crash-consistent raw disk image into a.build.BaseCacheDir via APFS clonefile, and re-adopts the image
// so recipes..efi-bundle continue seamlessly.
func (a *assembler) saveBaseCache(ctx context.Context, key string) error {
	a.cmd.say(fmt.Sprintf("base-image cache MISS (%s): unmounting and snapshotting clean base image", key[:12]))
	// NEVER clone a live mounted disk image: cleanly unmount all volumes and detach target.img first.
	if errs := a.close(ctx); len(errs) > 0 {
		return fmt.Errorf("base-image cache: failed to cleanly unmount before snapshot: %s", strings.Join(errs, "; "))
	}
	if err := a.writeBaseCacheEntry(key); err != nil {
		// Cache write failure (e.g. EXDEV across volumes) is non-fatal: warn and still continue the build.
		a.cmd.say("base-image cache: skipped saving entry: " + err.Error())
	} else {
		a.cmd.say(fmt.Sprintf("base-image cache SAVED (%s)", key[:12]))
	}
	// Re-attach and remount the image before recipes begin.
	return a.adoptFromDir(ctx, a.work, false)
}

func (a *assembler) writeBaseCacheEntry(key string) error {
	cacheDir := a.build.BaseCacheDir
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	finalDir := baseCacheEntryDir(cacheDir, key)
	if _, err := os.Stat(filepath.Join(finalDir, "meta.json")); err == nil {
		return nil // already populated
	}
	tmpDir, err := os.MkdirTemp(cacheDir, ".base-tmp-")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	if err := cloneBaseImage(a.config.Image, filepath.Join(tmpDir, "target.img")); err != nil {
		if isNoCloneErr(err) {
			return fmt.Errorf("work and cache dirs are on different volumes (%w)", err)
		}
		return err
	}
	for _, name := range []string{"uuids.env", "set-id.json", firmlinksFile} {
		data, err := os.ReadFile(filepath.Join(a.work, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && name == firmlinksFile {
				continue
			}
			return err
		}
		if err := os.WriteFile(filepath.Join(tmpDir, name), data, 0o644); err != nil {
			return err
		}
	}
	meta := baseCacheMeta{
		Schema:    baseCacheSchema,
		Key:       key,
		SizeBytes: a.config.SizeBytes,
		Name:      a.config.Name,
		Created:   a.build.now().UTC().Format(time.RFC3339),
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "meta.json"), append(metaBytes, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		if _, statErr := os.Stat(filepath.Join(finalDir, "meta.json")); statErr == nil {
			return nil
		}
		return err
	}
	ok = true
	pruneBaseCache(cacheDir, filepath.Base(finalDir), maxBaseCacheEntries)
	return nil
}

// pruneBaseCache removes the oldest base-* cache directories beyond keep (never removing keepName).
func pruneBaseCache(cacheDir, keepName string, keep int) {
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
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "base-") {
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
	// Newest first, with keepName always pinned to the front.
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

// cryptexKitInputsDigest hashes every verified kit-files.jsonl entry belonging to the cryptex inputs
// (golden-gate-userspace, golden-gate-shared-cache-install, and DriverKit donor) so the sealed cryptex
// cache key cryptographically covers all DMGs, stubs, locators, and builder assets in ~2 ms.
func (a *assembler) cryptexKitInputsDigest(recipePath, cachePath, driverKitPath string) (string, error) {
	c := a.config
	if c.kitDir == "" || recipePath == "" || cachePath == "" || driverKitPath == "" {
		return "", nil
	}
	listPath := filepath.Join(c.kitDir, files.ListName)
	f, err := os.Open(listPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	localDir := ""
	if c.Work != "" {
		localDir = filepath.Dir(filepath.Clean(c.Work))
	}
	rawPaths := []string{recipePath, cachePath, driverKitPath}
	prefixes := make([]string, 0, len(rawPaths))
	for _, p := range rawPaths {
		rel, ok := kitRelPrefix(p, c.kitDir, localDir)
		if !ok {
			return "", nil
		}
		prefixes = append(prefixes, rel)
	}
	matched := make([]bool, len(prefixes))
	h := sha256.New()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ent files.File
		if err := json.Unmarshal([]byte(line), &ent); err != nil {
			return "", fmt.Errorf("parse %s: %w", files.ListName, err)
		}
		hit := false
		for i, pref := range prefixes {
			if ent.Path == pref || strings.HasPrefix(ent.Path, pref+"/") {
				matched[i] = true
				hit = true
			}
		}
		if hit {
			_, _ = io.WriteString(h, line)
			_, _ = io.WriteString(h, "\n")
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	for _, ok := range matched {
		if !ok {
			return "", nil
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
