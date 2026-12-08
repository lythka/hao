package detect

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// Written is a fitted composed target as the pipeline reads it: four files under Composed/NAME.
type Written struct {
	Folder   string
	Assembly string        // Folder/assemblies/NAME-GOLDEN.json
	Doc      pyjson.Object // the assembly
	Release  string        // the release profile whose rows it builds from, or empty
	files    []file
}

type file struct {
	path string
	data []byte
}

// defaultAssembly is TARGET-GOLDEN, the assembly hao builds for a reviewed target (or for blank) by default.
func (t *Tree) defaultAssembly(target string) (string, pyjson.Object, error) {
	for _, n := range named(t.assemblies()) {
		a, err := readObject(filepath.Join(t.assemblies(), n+".json"))
		if err != nil {
			return "", nil, damaged("pipeline/assemblies/"+n+".json", err)
		}
		if (str(get(a, "target")) == target || target == blank) && n == target+"-"+pyStr(get(a, "golden_build")) {
			return n, a, nil
		}
	}
	return "", nil, fmt.Errorf("no assembly %s-GOLDEN for target %s", target, target)
}

// releaseProfile is the release profile whose rows a composed build takes: generic for blank (blank never boots alone;
// generic's rows are blank's and more), else the image profile the base assembly builds when it ships.
func (t *Tree) releaseProfile(base pyjson.Object) string {
	name := strings.TrimSuffix(filepath.Base(str(get(base, "patch_set"))), ".json")
	if name == blank {
		return generic
	}
	if prof, err := readObject(filepath.Join(t.images(), name+".json")); err == nil && truthy(get(prof, "release")) {
		return name
	}
	return ""
}

// Plan is what Materialize would write for the fitted composed target R, without writing it: its target, its OCLP profile,
// its image profile and its assembly. The assembly is the base's (blank-GOLDEN, or the reviewed target's whose overlay it
// shares) with this target, its own profile as the set, and no "hardware" input unless it keeps the overlay.
func (t *Tree) Plan(r *Target) (*Written, error) {
	if !r.fitted || (r.Support != Composed && r.Support != Partial) || r.Base == "" {
		return nil, fmt.Errorf("only a fitted composed target is written (support %s)", r.Support)
	}
	baseName, base, err := t.defaultAssembly(r.Base)
	if err != nil {
		return nil, err
	}
	variants := []any{}
	if set := t.rec.SetPath(str(get(base, "patch_set"))); strings.HasSuffix(set, ".json") {
		prof, err := readObject(set)
		if err != nil {
			return nil, err
		}
		variants = append(variants, list(get(prof, "variants"))...)
	}
	name, golden := r.Name, pyStr(get(base, "golden_build"))
	profile := obj("comment", profileComment(str(get(r.Doc, "model")), r.Base, r.Packs), "target", name,
		"target_file", "../targets/"+name+".json", "recipes", []any{}, "variants", variants)
	asm := clone(base).(pyjson.Object)
	release := t.releaseProfile(base)
	asm.Set("target", name)
	asm.Set("target_file", "../targets/"+name+".json")
	asm.Set("patch_set", "../profiles/"+name+".json")
	asm.Set("repo", fmt.Sprintf("store/images/%s-%s", name, golden))
	asm.Set("composed", obj("base", baseName, "overlay", orNull(r.Overlay), "support", string(r.Support),
		"deferred", anys(r.Deferred), "release_profile", orNull(release)))
	inputs := pyjson.Object{}
	for _, m := range get(base, "inputs").(pyjson.Object) {
		if m.Key != "hardware" || r.Overlay != "" {
			inputs = append(inputs, m)
		}
	}
	asm.Set("inputs", inputs)
	kept := asm[:0]
	for _, m := range asm {
		if m.Key != "cache_rebuild" && m.Key != "cache_rebuild_hook" {
			kept = append(kept, m)
		}
	}
	asm = kept
	folder := filepath.Join(t.Composed, name)
	w := &Written{Folder: folder, Doc: asm, Release: release, Assembly: filepath.Join(folder, "assemblies", name+"-"+golden+".json")}
	pb, err := pyjson.Dumps(profile, false)
	if err != nil {
		return nil, err
	}
	ab, err := pyjson.Encode(asm, pyjson.Style{Indent: 2})
	if err != nil {
		return nil, err
	}
	w.files = []file{
		{filepath.Join(folder, "targets", name+".json"), r.TargetBytes},
		{filepath.Join(folder, "oclp", name+".json"), r.ProfileBytes},
		{filepath.Join(folder, "profiles", name+".json"), pb},
		{w.Assembly, append(ab, '\n')},
	}
	return w, nil
}

// Files are the paths W has or will have.
func (w *Written) Files() []string {
	var out []string
	for _, f := range w.files {
		out = append(out, f.path)
	}
	return out
}

// Write puts W's files in place, each whole or not at all. Files already there must say the same, unless REPLACE (hao
// composes again: what it writes now is the current composition). When one cannot be written, those this call made new are
// taken away again.
func (w *Written) Write(replace bool) (err error) {
	if !replace {
		for _, f := range w.files {
			if have, err := os.ReadFile(f.path); err == nil && !bytes.Equal(have, f.data) {
				return fmt.Errorf("%s exists with other content: this Mac composes differently from when it was written", f.path)
			}
		}
	}
	var made []string
	defer func() {
		if err != nil {
			for _, p := range made {
				os.Remove(p)
				os.Remove(filepath.Dir(p)) // only when empty
			}
			os.Remove(w.Folder)
		}
	}()
	for _, f := range w.files {
		have, rerr := os.ReadFile(f.path)
		if rerr == nil && bytes.Equal(have, f.data) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(f.path), ".new-*")
		if err != nil {
			return err
		}
		_, err = tmp.Write(f.data)
		err = errors.Join(err, tmp.Chmod(0o644), tmp.Close())
		if err == nil {
			err = os.Rename(tmp.Name(), f.path)
		}
		if err != nil {
			os.Remove(tmp.Name())
			return err
		}
		if rerr != nil {
			made = append(made, f.path)
		}
	}
	return nil
}

// Materialize writes the fitted composed target R where the pipeline reads it and returns its assembly's path.
func (t *Tree) Materialize(r *Target, replace bool) (string, error) {
	w, err := t.Plan(r)
	if err != nil {
		return "", err
	}
	return w.Assembly, w.Write(replace)
}
