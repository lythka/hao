package assemble

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/programs"
)

// programHook keeps older kit scripts callable. Updated scripts hand their diagnostic receipt
// to the assembler, which verifies its installed file before publishing it on System.
func (a *assembler) programHook(ctx context.Context, it item) error {
	env := a.hookEnvironment(it)
	b, err := os.ReadFile(it.script)
	if err != nil {
		return err
	}
	if !bytes.Contains(b, []byte("# hao-program-receipt-v1")) {
		return a.kit(ctx, env, "sh", "-eu", it.script, a.mounts["system"])
	}
	tmp, err := os.MkdirTemp(a.work, "program-receipt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	name := filepath.Join(tmp, "receipt.json")
	if err = a.kit(ctx, env, "sh", "-eu", it.script, a.mounts["system"], name); err != nil {
		return err
	}
	b, err = os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) && it.recipe == "golden-gate-control-center-guards" {
		return nil
	} // its already-applied path
	if err != nil {
		return err
	}
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	return programs.Receipt(ctx, sys, it.recipe, b)
}
