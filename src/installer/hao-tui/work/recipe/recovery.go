package recipe

import (
	"os"
	"slices"
	"strings"
)

// The Recovery's set, as tools/hao/src/recovery.py asks for it.
const (
	recoverySet   = "recovery"                // pipeline/sets/recovery.txt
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
		def, err := readObject(t.path("packs", name+".json"))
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
	names, err := t.Names(t.path("pipeline", "sets", recoverySet+".txt"))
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
