// Package quad makes the row metal_quad_runtime_golden_gate: OCLP's Intel GPU runtime with hao's quad and SIMD helpers
// added, and the HD 4000 compiler with its active-mask emitter repaired (src/cache/metallib/lib/quad_runtime.py). The
// quad-runtime worker (metal/shaders/quad-runtime, row quad_runtime) does both in one process with the compiler's own
// LLVM; here the compiler is signed ad hoc, SHA256SUMS is written, and the row takes its place only when it checks.
package quad

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/internal/core/artifact"
	"github.com/lythka/hao/internal/core/producer"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/core/worker"
)

const (
	// Row is the row the step makes; WorkerRow the worker that makes it.
	Row       = "metal_quad_runtime_golden_gate"
	WorkerRow = "quad_runtime"

	split    = "System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split"
	compiler = "System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE.dylib"
	// OCLP's files in the row oclp_hardware, as src/cache/metallib/metallib quad_target names them
	llvm = "payload/13.2.1-25/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib"
	from = "payload/11.7.10"
	what = "the HD 4000's GPU runtime"
)

// Request is what the worker is asked: OCLP's three files.
type Request struct {
	LLVM     string `json:"llvm"`
	Runtime  string `json:"runtime"`
	Compiler string `json:"compiler"`
}

// Phases are the worker's phases in the app's words.
var Phases = []worker.Phase{{ID: "check", Doing: "checking OCLP's graphics files"}, {ID: "assemble", Doing: "assembling the GPU helpers", Unit: "helpers"},
	{ID: "write", Doing: "writing the GPU runtime"}}

// Stops are the words for the worker's own stop. OCLP's files are the ones the release names, so one the worker
// refuses was changed after it was made.
var Stops = map[string]func(map[string]string) *work.Stop{
	"input-differs": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "OCLP's Intel graphics files are not the ones hao knows", Why: strings.TrimSpace(f["file"] + ": " + f["reason"] + " " + f["helper"] + f["symbol"]),
			Left: "nothing was put in place", Do: []string{"Start again: hao makes OCLP's part again when it is not the right one."}}
	},
}

// Config is what the row is made from.
type Config struct {
	Store artifact.RowStore // the row, the worker's row, and what each must be
	OCLP  string            // the row oclp_hardware
	Work  string            // a folder of this user's on the row's volume

	run     func(ctx context.Context, rep *work.Report, r Request, out string) (map[string]string, error) // tests: the files' sha256
	reserve func(b []byte) ([]byte, error)
}

// Make makes the row, or keeps it when it is whole.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer func() {
		var s *work.Stop
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		} else if err != nil && !errors.As(err, &s) {
			err = work.StopFailed(what+" could not be made", err)
		}
	}()
	row, ok := c.Store.Find(Row)
	if !ok {
		return fmt.Errorf("hao's files have no row %s", Row)
	}
	if row.Check(ctx, nil) == nil {
		rep.Keep()
		return nil
	}
	if c.run == nil {
		w, ok := c.Store.Find(WorkerRow)
		if !ok || len(w.SHA256()) != 64 {
			return fmt.Errorf("hao's files have no checksum for %s", WorkerRow)
		}
		c.run = func(ctx context.Context, rep *work.Report, r Request, out string) (map[string]string, error) {
			res, err := worker.Worker{Path: w.Path(), SHA256: w.SHA256(), Phases: Phases, Stops: Stops}.Run(ctx, rep, r, out)
			if err != nil {
				return nil, err
			}
			sums := map[string]string{}
			for _, f := range res.Files {
				sums[f.Path] = f.SHA256 // read back by work/worker
			}
			return sums, nil
		}
	}
	dir, err := os.MkdirTemp(c.Work, "quad-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	out, stage := filepath.Join(dir, "worker"), filepath.Join(dir, "row")
	if err := errors.Join(os.Mkdir(out, 0o700), os.Mkdir(stage, 0o755)); err != nil {
		return err
	}
	made, err := c.run(ctx, rep, Request{filepath.Join(c.OCLP, llvm), filepath.Join(c.OCLP, from, split), filepath.Join(c.OCLP, from, compiler)}, out)
	if err != nil {
		return err
	}
	// the compiler is signed under its own name, as adhoc_sign.sign signs it; then the row as the producer leaves it
	icbe := filepath.Join(out, filepath.Base(compiler))
	if outb, err := exec.CommandContext(ctx, "/usr/bin/codesign", "-f", "-s", "-", icbe).CombinedOutput(); err != nil {
		return fmt.Errorf("codesign: %w: %s", err, strings.TrimSpace(string(outb)))
	}
	b, err := os.ReadFile(icbe)
	if err == nil {
		if c.reserve != nil {
			b, err = c.reserve(b)
		} else {
			res, rerr := producer.Default().Run(ctx, producer.OpCodesigReserve, producer.Request{
				Settings: producer.CodesigReserveRequest{Bytes: b},
			})
			if rerr != nil {
				err = rerr
			} else if out, ok := res.Output.(producer.CodesigReserveResult); !ok {
				err = fmt.Errorf("codesig reserve returned unexpected output %T", res.Output)
			} else {
				b = out.Bytes
			}
		}
	}
	if err == nil {
		err = errors.Join(os.WriteFile(icbe, b, 0o755), os.Chmod(icbe, 0o755), os.Chmod(filepath.Join(out, filepath.Base(split)), 0o644))
	}
	if err != nil {
		return err
	}
	staged := row.At(stage)
	sums := made[filepath.Base(split)] + "  " + split + "\n" + work.SHA256(b) + "  " + compiler + "\n"
	for _, rel := range []string{split, compiler} {
		if err := staged.Complete(rel, filepath.Join(out, filepath.Base(rel))); err != nil {
			return err
		}
	}
	file := filepath.Join(stage, "SHA256SUMS")
	if err := errors.Join(os.WriteFile(file, []byte(sums), 0o644), os.Chmod(file, 0o644)); err != nil {
		return err
	}
	if err := staged.Check(ctx, nil); err != nil {
		return &work.Stop{What: what + " did not come out as this release expects", Why: "a checksum is different", Left: "nothing was put in place",
			Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
	}
	// what is at the row's place is not the row (it did not check): the producer's folder replaces it, as there
	if err := errors.Join(os.RemoveAll(row.Path()), os.MkdirAll(filepath.Dir(row.Path()), 0o755)); err != nil {
		return err
	}
	if err := os.Rename(stage, row.Path()); err != nil {
		return err
	}
	rep.Note("assembled, repaired, signed and checked")
	return nil
}
