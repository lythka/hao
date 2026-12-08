package make

import (
	"fmt"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// WholeFile is the patch for a file that is one whole source: a file of hao's, or an unchanged file of a donor.
// REPLACES is the sha256 of the file that is at the path before, empty when there is none.
func WholeFile(recipe, path string, source File, replaces string, why Reason, attr Attributes) (Patch, error) {
	if source.Name == patch.InputName {
		return Patch{}, fmt.Errorf("%s: a file that is its own input needs no patch", path)
	}
	return Patch{Recipe: recipe, Path: path, Kind: patch.KindFile, Input: replaces, Sources: []File{source}, Mode: attr.Mode, Owner: attr.Owner,
		Flags: attr.Flags, Reasons: []Reason{why}, Holds: patch.Ours}, nil
}

// LateFromSpec is the patch of a format 2 change of kind late: the function, its arguments and why. INPUT is the
// sha256 of the file it follows when that is known when hao is made (the output of the recipe's own edits).
func LateFromSpec(recipe string, spec *Spec, input string, attr Attributes) (Patch, error) {
	if spec.Format != 2 || spec.Kind != patch.KindLate || spec.Late == nil {
		return Patch{}, fmt.Errorf("%s is not a late change", spec.Path)
	}
	if err := spec.Late.Check(); err != nil {
		return Patch{}, err
	}
	why := Reason{ID: spec.Edits[0].ID, Text: spec.Edits[0].Reason}
	for _, e := range spec.Edits[1:] {
		why.Text += "; " + e.Reason
	}
	if len(why.Text) > patch.MaxReason {
		why.Text = why.Text[:patch.MaxReason-3] + "..."
	}
	return Patch{Recipe: recipe, Path: spec.Path, Kind: patch.KindLate, Input: input, Mode: attr.Mode, Owner: attr.Owner, Flags: attr.Flags,
		Reasons: []Reason{why}, Late: spec.Late, Holds: patch.Ours}, nil
}
