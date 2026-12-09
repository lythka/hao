package cryptex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// TestRealFamily takes a real verified family from a store as the build phase does, checks it against the real spec,
// and asks the fold's questions about it with the OS cryptex a real build installed; the Python modules answer the
// same questions on the same files. It reads only; the System's own files, which a build audits and the fold removes,
// are not on a build Mac.
//
//	HAO_CACHE_RECIPE    a copy of golden-gate-shared-cache-install's staged folder
//	HAO_CACHE_STORE     a family store of this test's own with one staged entry: in/KEY/
//	HAO_CACHE_BUILT_OS  the OS cryptex the userspace step built, attached read-only
//	HAO_CRYPTEX_SYSTEM  a mounted System volume of the same macOS build
func TestRealFamily(t *testing.T) {
	e := need(t, "HAO_CACHE_RECIPE", "HAO_CACHE_STORE", "HAO_CACHE_BUILT_OS", "HAO_CRYPTEX_SYSTEM", "HAO_CRYPTEX_PYTHON", "HAO_CRYPTEX_WORK")
	ctx := context.Background()
	config := filepath.Join(e["HAO_CACHE_RECIPE"], "build/cache")
	text, err := os.ReadFile(filepath.Join(config, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ReadSpec(text)
	if err != nil {
		t.Fatal(err)
	}
	inventory := entryOf(t, filepath.Join(config, "inputs.json"))
	digests := map[string]string{}
	for _, role := range spec.roles() {
		if digests[role], err = pinned(filepath.Join(config, spec.Rows[role]+".pin")); err != nil {
			t.Fatal(err)
		}
		// the staged rows are the pinned ones
		if got, _ := fileSHA256(ctx, filepath.Join(e["HAO_CACHE_RECIPE"], "inputs", spec.Rows[role])); got != digests[role] {
			t.Errorf("row %s: %s is not its pin %s", role, got, digests[role])
		}
	}
	tools := realTools(t, e["HAO_CRYPTEX_PYTHON"])
	key := FamilyKey(spec.doc, inventory, digests)
	out, err := tools.Kit(ctx, e["HAO_CRYPTEX_PYTHON"], "-I", "-B", filepath.Join(e["HAO_CACHE_RECIPE"], "family_store.py"), "key", config)
	if err != nil || strings.TrimSpace(string(out)) != key || !exists(filepath.Join(e["HAO_CACHE_STORE"], "in", key)) {
		t.Fatalf("key %s, the Python module's %s (%v)", key, out, err)
	}
	// the source inventory's rows of the OS cryptex, against the cryptex a real build installed
	os26 := pyjson.New().Set("files", slices.DeleteFunc(slices.Clone(inventory.List("files")), func(v any) bool { return v.(*pyjson.Object).Str("view") != "os" }))
	audited, err := auditSources(ctx, os26, e["HAO_CRYPTEX_SYSTEM"], e["HAO_CACHE_BUILT_OS"])
	if err != nil {
		t.Fatal(err)
	}
	r := &Rebuild{Tools: tools, System: e["HAO_CRYPTEX_SYSTEM"], Recipe: e["HAO_CACHE_RECIPE"], Target: realTarget(t), machine: "arm64", euid: func() int { return 0 }}
	if err := r.preflight(spec, e["HAO_CACHE_BUILT_OS"], spec.Space); err != nil {
		t.Fatal(err)
	}
	family := filepath.Join(e["HAO_CRYPTEX_WORK"], "family")
	if err := os.RemoveAll(family); err != nil {
		t.Fatal(err)
	}
	store := &FamilyStore{Folder: e["HAO_CACHE_STORE"], Key: key, say: t.Logf, now: time.Now}
	hit, err := store.Restore(ctx, nil, family, func(found string) error { return spec.VerifyFamily(ctx, found) })
	if err != nil || !hit {
		t.Fatal("the staged family was not taken", err)
	}
	a, err := loadArtifact(family)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := readReviewed(filepath.Join(e["HAO_CACHE_RECIPE"], "build/fold/providers.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRoots(a.roots, rev); err != nil {
		t.Fatal(err)
	}
	dyld := filepath.Join(e["HAO_CACHE_BUILT_OS"], dyldDir)
	workspace := filepath.Join(e["HAO_CRYPTEX_WORK"], "match")
	os.RemoveAll(workspace)
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	edits, err := r.laterEdits(dyld, a)
	if err != nil {
		t.Fatal(err)
	}
	input, err := matchInput(ctx, dyld, a.inputs, workspace, edits)
	if err != nil {
		t.Fatal(err)
	}
	images, err := cachefix.ImagePaths(family)
	if err != nil {
		t.Fatal(err)
	}
	_, left := stillLoaded(e["HAO_CRYPTEX_SYSTEM"], images, rev.notLoaded, a.roots)
	code := `import json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import fold
from cache_pages import resign_file
family, dyld, workspace = sys.argv[2:5]
art = fold.load_artifact(family)
fold.check_roots(art['roots'], *fold.reviewed())
print(json.dumps(dict(files=art['files'], roots=art['roots'], inputs=art['inputs'], providers=art['providers'],
    match=fold.match_input(dyld, art['inputs'], workspace, resign_file, fold.later_edits(dyld, family)),
    images=len(fold.prespecialization.image_paths(family)), not_loaded=fold.not_loaded())))
`
	out, err = tools.Kit(ctx, e["HAO_CRYPTEX_PYTHON"], "-I", "-B", "-c", code, filepath.Join(e["HAO_CACHE_RECIPE"], "build/fold"), family, dyld, workspace)
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		Files, Roots      []string
		Inputs, Providers map[string]string
		Match             any
		Images            int
		NotLoaded         []string `json:"not_loaded"`
	}
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	var match any
	json.Unmarshal(mustJSON(input), &match)
	if !slices.Equal(a.files, want.Files) || !slices.Equal(a.roots, want.Roots) || len(a.inputs) != len(want.Inputs) || len(a.providers) != len(want.Providers) ||
		string(mustJSON(match)) != string(mustJSON(want.Match)) || len(images) != want.Images || !slices.Equal(rev.notLoaded, want.NotLoaded) {
		t.Errorf("the fold's reading differs from the Python module's:\n%v %v %v %d\n%s", a.files, a.roots, input, len(images), out)
	}
	for k, v := range want.Inputs {
		if a.inputs[k] != v {
			t.Errorf("input %s: %s, the Python module %s", k, a.inputs[k], v)
		}
	}
	for k, v := range want.Providers {
		if a.providers[k] != v {
			t.Errorf("provider %s: %s, the Python module %s", k, a.providers[k], v)
		}
	}
	t.Logf("key %s; %d OS rows audited; family of %d cache files taken from the store and verified; %d roots, all reviewed; input %s; %d images; "+
		"on a System that still has every provider the gate would name %d files beside the roots", key, audited, len(a.files), len(a.roots), mustJSON(input), len(images), len(left))
	if err := os.RemoveAll(family); err != nil {
		t.Fatal(err)
	}
}
