package recipe

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao/core/pyjson"
)

// The Recovery's set, as tools/hao/src/recovery.py asks for it.
const (
	recoverySet   = "recovery"                // release/sets/recovery.txt
	recoveryPacks = "recovery,recovery-mbp92" // opt-in packs; each is used for a target its detect rule selects
)

// RecoveryPacks are the Recovery's packs the target file TARGET takes, by each pack's detect rule (any Intel Mac, its board
// id): the generic target gets the common Recovery recipes, not one Mac's drivers.
func (t *Tree) RecoveryPacks(target string) ([]string, error) {
	tg, err := readObject(target)
	if err != nil {
		return nil, err
	}
	board, isBoard := get(tg, "board_id").(string)
	out := []string{}
	for _, name := range strings.Split(recoveryPacks, ",") {
		def, err := readObject(filepath.Join(t.packsDir(), name+".json"))
		if err != nil {
			return nil, err
		}
		d := get(def, "detect")
		if truthy(get(d, "any_intel")) || isBoard && slices.Contains(strs(get(d, "board_ids")), board) {
			out = append(out, name)
		}
	}
	return out, nil
}

// RecoverySet writes the recovery set's recipes of PACKS, in its order, to the file OUT: a recipe of a pack the target does
// not take is left out before its requirements are looked at.
func (t *Tree) RecoverySet(packs []string, out string) error {
	names, err := t.Names(t.path("release", "sets", recoverySet+".txt"))
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, n := range names {
		p, err := t.Recipe(n)
		if err != nil {
			return err
		}
		if pack, ok := get(p, "pack").(string); ok && slices.Contains(packs, pack) {
			b.WriteString(n + "\n")
		}
	}
	return os.WriteFile(out, []byte(b.String()), 0o666)
}

// Split is the Recovery's overlays as its installer takes them.
type Split struct {
	Overlays []string // the overlays for the BaseSystem, by folder
	ESP      string   // the overlay for the installer's EFI partition; empty when no recipe has a file for it
	Kexts    []string // the kexts OpenCore adds, in order: the recipes' kexts.txt in the recovery set's order
}

// SplitEFI moves the EFI/ files of the overlays in OUT (the Recovery's kexts, which OpenCore adds) into an overlay of their
// own, OUT/recovery-esp, written onto the installer's EFI partition and never into the BaseSystem, as
// tools/hao/src/recovery.py does after it made the overlays.
func (t *Tree) SplitEFI(out string) (*Split, error) {
	s, err := t.splitEFI(out)
	if err != nil {
		return nil, refuse("the Recovery's files for the EFI partition could not be set apart", err)
	}
	return s, nil
}

func (t *Tree) splitEFI(out string) (*Split, error) {
	esp := filepath.Join(out, "recovery-esp")
	manifests := manifestFiles(out)
	moved := map[string]any{}
	for _, file := range manifests {
		m, err := readObject(file)
		if err != nil {
			return nil, err
		}
		files, _ := get(m, "files").(*pyjson.Object)
		keep, efi := pyjson.New(), 0
		for key, value := range files.All() {
			if !strings.HasPrefix(key, "EFI/") {
				keep.Set(key, value)
				continue
			}
			efi++
			dest := filepath.Join(esp, "files", key)
			if err := os.MkdirAll(filepath.Dir(dest), 0o777); err != nil {
				return nil, err
			}
			if err := os.Rename(filepath.Join(filepath.Dir(file), "files", key), dest); err != nil {
				return nil, err
			}
			moved[key] = value
		}
		if efi == 0 {
			continue
		}
		dirs := pyjson.New()
		all, _ := get(m, "dirs").(*pyjson.Object)
		for key, value := range all.All() {
			if !strings.HasPrefix(key, "EFI") {
				dirs.Set(key, value)
			}
		}
		m.Set("files", keep)
		m.Set("dirs", dirs)
		if err := writeJSON(file, m, true); err != nil {
			return nil, err
		}
	}
	s := &Split{}
	if len(moved) > 0 {
		s.ESP = esp
		if err := writeJSON(filepath.Join(esp, "manifest.json"), map[string]any{"format": 1, "pack": "recovery-esp", "phase": "installer", "files": moved}, true); err != nil {
			return nil, err
		}
	}
	names, err := t.Names(t.path("release", "sets", recoverySet+".txt"))
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(t.Patches, name, "kexts.txt"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if text := strings.TrimSpace(line); text != "" && !strings.HasPrefix(line, "#") {
				s.Kexts = append(s.Kexts, text)
			}
		}
	}
	for _, file := range manifests {
		if filepath.Dir(file) != esp {
			s.Overlays = append(s.Overlays, filepath.Dir(file))
		}
	}
	return s, nil
}

// manifestFiles are the manifests of the overlays in OUT, in the order of their folders' names.
func manifestFiles(out string) []string {
	found, _ := filepath.Glob(filepath.Join(out, "*", "manifest.json"))
	slices.SortFunc(found, func(a, b string) int { return strings.Compare(filepath.Dir(a), filepath.Dir(b)) })
	return found
}
