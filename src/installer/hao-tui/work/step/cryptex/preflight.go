package cryptex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// PlannedFile is one System file a recipe's overlay will install before the cache rebuild runs.
type PlannedFile struct {
	Recipe string // owning recipe name
	Path   string // relative to System root, no leading slash
	SHA256 string // staged file sha256 from the overlay plan
}

// PreflightKit checks the cache rebuild's staged config, asset pins, and every pre-cache overlay file that appears in
// inputs.json BEFORE the assembler erases a disk or copies macOS 27's System. A mismatch stops in <1 s instead of
// failing 10–20 minutes into cache-install.
func PreflightKit(ctx context.Context, cacheDir, filesDir string, planned []PlannedFile) error {
	config := filepath.Join(cacheDir, "build/cache")
	text, err := os.ReadFile(filepath.Join(config, "config.json"))
	if err != nil {
		return err
	}
	spec, err := ReadSpec(text)
	if err != nil {
		return err
	}
	inventory, err := readObject(filepath.Join(config, "inputs.json"))
	if err != nil {
		return err
	}
	if format, ok := inventory.Int("format"); !ok || format != 1 || inventory.Str("build") != spec.Build {
		return halt(4, "cache source inventory belongs to another build")
	}
	if space, ok := inventory.Int("install_space_bytes"); !ok || space <= 0 {
		return halt(4, "invalid cache installation space budget")
	}
	selPath := filepath.Join(config, "selection.json")
	if !regular(selPath) {
		return halt(4, "missing cache rebuild provider selection: %s", selPath)
	}
	selection, err := readObject(selPath)
	if err != nil {
		return &work.Stop{
			What: "the shared-cache provider selection cannot be read",
			Why:  err.Error(),
			Left: "nothing was erased or written",
			Do:   []string{"Stage the kit again from verified inputs, then build again."},
			Err:  err,
		}
	}
	rev, err := readReviewed(filepath.Join(cacheDir, "build/fold/providers.txt"))
	if err != nil {
		return err
	}
	if providers := selection.Obj("providers"); providers != nil {
		roots := make([]string, 0, providers.Len())
		for _, k := range providers.Keys() {
			roots = append(roots, strings.TrimLeft(providers.Str(k), "/"))
		}
		if err := checkRoots(roots, rev); err != nil {
			return &work.Stop{
				What: "the shared-cache provider selection does not match providers.txt",
				Why:  err.Error(),
				Left: "nothing was erased or written",
				Do:   []string{"Reconcile selection.json and build/fold/providers.txt, then build again."},
				Err:  err,
			}
		}
	}
	for _, role := range spec.roles() {
		want, err := pinned(filepath.Join(config, spec.Rows[role]+".pin"))
		if err != nil {
			return err
		}
		path := filepath.Join(cacheDir, "inputs", spec.Rows[role])
		if got, err := work.HashFile(ctx, nil, path, nil); err != nil || !regular(path) || got != want {
			return &work.Stop{
				What: "a shared-cache rebuild asset does not match this release",
				Why:  fmt.Sprintf("cache rebuild asset %s (%s) differs from its pin", role, spec.Rows[role]),
				Left: "nothing was erased or written",
				Do:   []string{"Stage the kit again from verified inputs, then build again."},
				Err:  halt(4, "cache rebuild asset hash differs: %s", role),
			}
		}
	}
	lastWriter := make(map[string]PlannedFile, len(planned))
	for _, f := range planned {
		lastWriter[strings.TrimLeft(f.Path, "/")] = f
	}
	for _, v := range inventory.List("files") {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		row, _ := v.(*pyjson.Object)
		if row == nil || row.Str("view") != "system" {
			continue
		}
		logical := row.Str("path")
		rel := strings.TrimLeft(logical, "/")
		f, ok := lastWriter[rel]
		if !ok {
			continue
		}
		if f.SHA256 == row.Str("sha256") {
			continue
		}
		matched := false
		if wantID := row.Str("code_identity"); wantID != "" && filesDir != "" {
			if data, err := os.ReadFile(filepath.Join(filesDir, rel)); err == nil && work.SHA256(data) == f.SHA256 {
				if gotID, err := CodeIdentity(data); err == nil && gotID == wantID {
					matched = true
				}
			}
		}
		if !matched {
			return &work.Stop{
				What: "a recipe's staged file differs from the verified shared-cache input inventory",
				Why:  fmt.Sprintf("%s (from %s): staged sha256 %s differs from pinned %s", logical, f.Recipe, f.SHA256, row.Str("sha256")),
				Left: "nothing was erased or written",
				Do:   []string{"Rebuild the recipe's overlay or update pipeline/cache-rebuild/" + spec.Build + "-inputs.json, then build again."},
				Err:  halt(4, "cache source differs from the verified build: %s", logical),
			}
		}
	}
	return nil
}
