package make

import (
	"context"
	"fmt"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// Link is one recipe's change of a file that several recipes change.
type Link struct {
	Recipe       string
	Spec         *Spec
	Entitlements []byte // the file its sign.entitlements_from names
	Attr         Attributes
}

// FromChain makes the patches of the recipes that change one file, in their order. Today's materialiser applies every
// recipe's edits to the unsigned file and signs once, after the last; a set that ends earlier gets the file signed
// after its own last recipe. So link k here makes exactly that file, sign(edits k(... edits 1(ORIGIN))), from the
// file link k-1 made: each link is a file that is installed for some set, the last one is byte for byte the file a
// full set has today, and the signature is never made over an older signature.
func FromChain(ctx context.Context, origin []byte, links []Link) ([]*Result, error) {
	unsigned, before := origin, origin
	var sign *Sign
	var ents []byte
	var out []*Result
	for _, l := range links {
		if l.Spec.IsDoc() {
			return nil, fmt.Errorf("%s: a document's chain needs no signing: make each link with FromSpec", l.Spec.Path)
		}
		edited, places, err := l.Spec.Resolve(unsigned)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", l.Recipe, err)
		}
		if l.Spec.Sign != nil { // the last recipe that says how to sign decides, as today
			sign, ents = l.Spec.Sign, l.Entitlements
		}
		res := &Result{Edited: edited, Output: edited, Places: places}
		p := Patch{Recipe: l.Recipe, Path: l.Spec.Path, Kind: patch.KindBytes, Mode: l.Attr.Mode, Owner: l.Attr.Owner, Flags: l.Attr.Flags,
			Sources: []File{Bytes(patch.InputName, before)}, Holds: patch.Ours}
		if l.Spec.Format == 2 {
			p.Holds, p.HoldsWhy = l.Spec.Holds, l.Spec.HoldsWhy
		}
		group := map[string]int{}
		for _, e := range l.Spec.Edits {
			group[e.ID] = len(p.Reasons)
			p.Reasons = append(p.Reasons, Reason{e.ID, e.Reason})
		}
		if sign != nil {
			if res.Output, err = SignFile(ctx, edited, sign, origin, ents); err != nil {
				return nil, fmt.Errorf("%s: %w", l.Recipe, err)
			}
			group[SignatureReason] = len(p.Reasons)
			p.Reasons = append(p.Reasons, Reason{SignatureReason, signText(sign)})
		}
		p.Target = Bytes("output", res.Output)
		if p.Pieces, err = inPlace(before, res.Output, places, group, sign != nil); err != nil {
			return nil, fmt.Errorf("%s: %w", l.Recipe, err)
		}
		res.Patch = p
		out = append(out, res)
		unsigned, before = edited, res.Output
	}
	return out, nil
}
