package delta

import (
	"reflect"
	"slices"
	"strings"
)

// EntryDiff describes a path whose delta entry changed between A and B.
type EntryDiff struct {
	Path   string `json:"path"`
	Before Entry  `json:"before"`
	After  Entry  `json:"after"`
}

// DeltaDiff compares two Delta ledgers (for `hao diff <A> <B>`).
type DeltaDiff struct {
	Part      Part        `json:"part"`
	OnlyA     []Entry     `json:"only_a,omitempty"`
	OnlyB     []Entry     `json:"only_b,omitempty"`
	Changed   []EntryDiff `json:"changed,omitempty"`
	SameCount int         `json:"same_count"`
}

// Equal reports whether A and B have identical entries.
func (d *DeltaDiff) Equal() bool {
	return len(d.OnlyA) == 0 && len(d.OnlyB) == 0 && len(d.Changed) == 0
}

// Diff computes the structural difference between two Deltas.
func Diff(a, b *Delta) *DeltaDiff {
	out := &DeltaDiff{}
	if a != nil {
		out.Part = a.Part
	} else if b != nil {
		out.Part = b.Part
	}
	mapA := map[string]Entry{}
	mapB := map[string]Entry{}
	if a != nil {
		for _, e := range a.Entries {
			mapA[e.Path] = e
		}
	}
	if b != nil {
		for _, e := range b.Entries {
			mapB[e.Path] = e
		}
	}
	for p, ea := range mapA {
		eb, ok := mapB[p]
		if !ok {
			out.OnlyA = append(out.OnlyA, ea)
			continue
		}
		if reflect.DeepEqual(ea, eb) {
			out.SameCount++
		} else {
			out.Changed = append(out.Changed, EntryDiff{Path: p, Before: ea, After: eb})
		}
	}
	for p, eb := range mapB {
		if _, ok := mapA[p]; !ok {
			out.OnlyB = append(out.OnlyB, eb)
		}
	}
	slices.SortFunc(out.OnlyA, func(x, y Entry) int { return strings.Compare(x.Path, y.Path) })
	slices.SortFunc(out.OnlyB, func(x, y Entry) int { return strings.Compare(x.Path, y.Path) })
	slices.SortFunc(out.Changed, func(x, y EntryDiff) int { return strings.Compare(x.Path, y.Path) })
	return out
}
