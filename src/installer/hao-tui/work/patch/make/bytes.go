package make

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// SignatureReason is the reason of the pieces that signing changed.
const SignatureReason = "signature"

func signText(g *Sign) string {
	out := "ad hoc signature of the changed file, made once when hao was made"
	if g.Identifier != "" {
		out += ", identifier " + g.Identifier
	}
	if len(g.Preserve) > 0 {
		out += ", keeping the file's " + strings.Join(g.Preserve, ", ")
	}
	if g.Slice != "" {
		out += ", of the " + g.Slice + " slice alone"
	}
	if src := g.EntitlementsFrom; src != nil {
		from := src["path"]
		if from == "" {
			from = strings.TrimSpace("row " + src["row"] + " " + src["source"])
		}
		out += ", with the entitlements of " + from
	}
	return out
}

// Attributes are how the made file is installed.
type Attributes struct {
	Mode, Owner string
	Flags       []string
}

// Result is a patch the maker worked out from a spec, and the file it makes.
type Result struct {
	Patch  Patch
	Output []byte // the file the patch makes, signature included
	Edited []byte // the file after the edits and before signing: what format 1's "expect" names
	Places []Place
}

// FromSpec makes the patch of SPEC for the file INPUT: the edits are resolved against it, the result is signed as the
// spec says (ENTITLEMENTS is the file sign.entitlements_from names), and every byte that differs is accounted for by
// the edit whose place it is in, or by the signature.
func FromSpec(ctx context.Context, recipe string, spec *Spec, input, entitlements []byte, attr Attributes) (*Result, error) {
	if spec.Format == 2 && spec.Kind != patch.KindBytes && spec.Kind != patch.KindDoc {
		return nil, fmt.Errorf("%s is a %s change: its own program makes it, not an edit of bytes or keys", spec.Path, spec.Kind)
	}
	edited, places, err := spec.Resolve(input)
	if err != nil {
		return nil, err
	}
	res := &Result{Edited: edited, Output: edited, Places: places}
	p := Patch{Recipe: recipe, Path: spec.Path, Mode: attr.Mode, Owner: attr.Owner, Flags: attr.Flags,
		Sources: []File{Bytes(patch.InputName, input)}, Holds: patch.Ours}
	if spec.Format == 2 {
		p.Holds, p.HoldsWhy = spec.Holds, spec.HoldsWhy
	}
	for _, e := range spec.Edits {
		p.Reasons = append(p.Reasons, Reason{e.ID, e.Reason})
	}
	if spec.IsDoc() {
		if spec.Sign != nil {
			return nil, fmt.Errorf("a document is not signed")
		}
		p.Kind = patch.KindDoc
		if p.Changes, err = spec.Changes(); err != nil {
			return nil, err
		}
		p.Target = Bytes("output", edited)
		res.Patch = p
		return res, nil
	}
	if spec.Sign != nil {
		if res.Output, err = SignFile(ctx, edited, spec.Sign, input, entitlements); err != nil {
			return nil, err
		}
		p.Reasons = append(p.Reasons, Reason{SignatureReason, signText(spec.Sign)})
	}
	group := map[string]int{}
	for i, r := range p.Reasons {
		group[r.ID] = i
	}
	p.Kind = patch.KindBytes
	p.Target = Bytes("output", res.Output)
	if p.Pieces, err = inPlace(input, res.Output, places, group, spec.Sign != nil); err != nil {
		return nil, err
	}
	if _, inserted := Totals(p.Pieces); spec.Sign != nil && inserted > max(64<<10, int64(len(res.Output))/8) {
		// Signing moved what follows it (the slices of a universal file): offset by offset nearly everything
		// differs. The file is then a splice of its input, and what is not a copy is counted with the signature.
		if p.Pieces, err = Diff(ctx, [][]byte{input}, res.Output, DiffOptions{}); err != nil {
			return nil, err
		}
		for i := range p.Pieces {
			p.Pieces[i].Group = group[SignatureReason]
		}
		p.Kind = patch.KindSplice
		p.Reasons[group[SignatureReason]].Text += "; it moved the parts of the file, so the edits' own bytes are counted here too"
	}
	res.Patch = p
	return res, nil
}

// inPlace compares two files offset by offset. A place is inserted whole; any other byte that differs belongs to the
// signature when the file was signed, and is an error when it was not: a change nobody declared.
func inPlace(input, output []byte, places []Place, group map[string]int, signed bool) ([]Piece, error) {
	sorted := append([]Place(nil), places...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].At < sorted[j].At })
	var pieces []Piece
	at := 0
	emit := func(g, source int, from, to int) {
		if to <= from {
			return
		}
		if n := len(pieces); n > 0 && pieces[n-1].Group == g && pieces[n-1].Source == source &&
			(source < 0 || pieces[n-1].Offset+pieces[n-1].Length == int64(from)) {
			pieces[n-1].Length += int64(to - from)
			return
		}
		pieces = append(pieces, Piece{Group: g, Source: source, Offset: int64(from), Length: int64(to - from)})
	}
	// gap accounts for output[from:to], which is outside every place.
	gap := func(from, to int) error {
		same := min(to, len(input))
		run := from
		for i := from; i < same; {
			if input[i] == output[i] {
				i++
				continue
			}
			j := i
			// Bytes that differ, and equal ones between them too few to be worth a copy of their own.
			for last := i; j < same && j-last < 8; j++ {
				if input[j] != output[j] {
					last = j
				}
			}
			for j > i && input[j-1] == output[j-1] {
				j--
			}
			if !signed {
				return fmt.Errorf("bytes at %#x changed and no edit accounts for them", i)
			}
			emit(0, 0, run, i)
			emit(group[SignatureReason], -1, i, j)
			i, run = j, j
		}
		emit(0, 0, run, max(run, same))
		if to > same {
			if !signed {
				return fmt.Errorf("the file grew by %d bytes and no edit accounts for them", to-same)
			}
			emit(group[SignatureReason], -1, max(from, same), to)
		}
		return nil
	}
	for _, p := range sorted {
		end := p.At + len(p.After)
		if p.At < at || end > len(output) {
			return nil, fmt.Errorf("%s: its place at %#x overlaps another or is past the end", p.Edit, p.At)
		}
		if err := gap(at, p.At); err != nil {
			return nil, err
		}
		emit(group[p.Edit], -1, p.At, end)
		at = end
	}
	if err := gap(at, len(output)); err != nil {
		return nil, err
	}
	// A copy is counted with the reason of what comes before it; one before every change belongs to the first.
	for i := range pieces {
		if pieces[i].Source >= 0 {
			if i > 0 {
				pieces[i].Group = pieces[i-1].Group
			} else if len(pieces) > 1 {
				pieces[i].Group = pieces[1].Group
			}
		}
	}
	return pieces, nil
}
