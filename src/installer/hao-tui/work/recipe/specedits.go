package recipe

import (
	"context"
	"fmt"
	"io"
	"os"

	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
)

// SpecEdits makes changed files from the recipes' own edit specs, with the maker of the patch engine: it finds each place
// in the file and signs the result. It is what a release's patch pack is made with, and what an installer uses as long as
// its release carries no pack.
type SpecEdits struct {
	specs map[string][]byte // nil for a trusted checkout; otherwise from the signed bootstrap kit
}

// Apply applies the specs of C in order to its input and signs once, at the end, as the last spec that signs says.
func (e SpecEdits) Apply(ctx context.Context, c Change, w io.Writer) error {
	input := make([]byte, c.Size)
	if _, err := io.ReadFull(io.NewSectionReader(c.Input, 0, c.Size), input); err != nil {
		return err
	}
	data := input
	var sign *mk.Sign
	for _, s := range c.Specs {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		var raw []byte
		var err error
		if e.specs == nil {
			raw, err = os.ReadFile(s.File)
		} else {
			raw = e.specs["patches/"+s.Recipe+"/"+s.Spec]
			if raw == nil {
				err = fmt.Errorf("missing signed edit spec %s/%s", s.Recipe, s.Spec)
			}
		}
		if err != nil {
			return err
		}
		spec, err := mk.ReadSpec(raw)
		if err != nil {
			return fmt.Errorf("%s %s: %w", s.Recipe, s.Spec, err)
		}
		if data, _, err = spec.Resolve(data); err != nil {
			return fmt.Errorf("%s %s: %w", s.Recipe, s.Spec, err)
		}
		if spec.Sign != nil {
			sign = spec.Sign
		}
	}
	if sign != nil {
		var entitlements []byte
		var err error
		if from := sign.EntitlementsFrom; from != nil { // another program's
			if entitlements, err = c.File(FileRef{Kind: from["kind"], Path: from["path"], Row: from["row"], Source: from["source"]}); err != nil {
				return err
			}
		}
		if data, err = mk.SignFile(ctx, data, sign, input, entitlements); err != nil {
			return fmt.Errorf("signing: %w", err)
		}
	}
	_, err := w.Write(data)
	return err
}
