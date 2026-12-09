// Command hao-assemble puts macOS 27 together from a staged kit into an image file, LOCAL/target.img, as
// pipeline/stages/golden-assemble.sh does with Python. It is for developers and for the builder VM, as root: the same kit is
// built with both and the volumes compared (cmd/hao-volumes).
//
//	hao-assemble -volgroup PROGRAM [-finish KINDS] [-no-cryptex-cache] [-unlisted-kit] KIT LOCAL
//
// KIT is the staged folder with its file list, checked before staging and building; -unlisted-kit says that the kit has
// none and is built as it is. LOCAL is new or empty. Nothing but the new image file is written to as a disk.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/opencore"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/programs"
)

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) > 1 && os.Args[1] == "recipe-step" {
		return recipeStep(os.Args[2:])
	}

	volgroup := flag.String("volgroup", "", "our program that groups System and Data (src/build volgroup)")
	finish := flag.String("finish", "", "what is left to the target: firmlinks,snapshot")
	noCache := flag.Bool("no-cryptex-cache", false, "neither reuse nor store sealed cryptex images")
	unlisted := flag.Bool("unlisted-kit", false, "build a kit that has no list of its files (one the Python stager made)")
	flag.Parse()
	if flag.NArg() != 2 {
		flag.Usage()
		return 2
	}
	dir, err1 := filepath.Abs(flag.Arg(0))
	local, err2 := filepath.Abs(flag.Arg(1))
	program, err3 := filepath.Abs(*volgroup)
	for _, err := range []error{err1, err2, err3} {
		if err != nil {
			return fail(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	kit, err := assemble.ReadKit(dir)
	if err != nil {
		return fail(err)
	}
	// nil: the kit is compared with the list made when it was staged, before staging and again before building
	var check func(context.Context, *work.Report) error
	if *unlisted {
		check = assemble.Unchecked("a developer's build of a kit that was staged without a list")
	}
	var made *assemble.Local
	const copies work.StepID = "copies"
	plan := work.Plan{Title: "Copying the kit's programs", Steps: []work.Step{{ID: copies, Name: "The kit's programs"}}}
	if err := follow(work.Begin(ctx, plan, func(r *work.Run) error {
		return r.Step(copies, func(sctx context.Context, rep *work.Report) (err error) {
			// the build below needs what Stage starts (it keeps this Mac awake) after this step has ended
			made, err = assemble.Staging{Kit: kit, Local: local, Runner: assemble.System{}, CheckKit: check}.Stage(context.WithoutCancel(sctx), rep)
			return err
		})
	})); err != nil {
		return fail(err)
	}
	r := assemble.Rendering{Local: made.Dir, NoCryptexCache: *noCache}
	if *finish != "" {
		r.Finish = strings.Split(*finish, ",")
	}
	config, err := kit.Render(r)
	if err == nil {
		err = config.WriteConfig(filepath.Join(made.Dir, "config.json"))
	}
	if err != nil {
		return fail(err)
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	b := &assemble.Build{StepTool: self, Config: config, Runner: assemble.System{}, Environ: made.Environ, VolGroup: program, CheckKit: check}
	if plan, err = b.Plan(); err != nil {
		return fail(err)
	}
	if err := follow(work.Begin(ctx, plan, b.Run)); err != nil {
		return fail(err)
	}
	return 0
}

// recipeStep serves the two operations shared by the transitional cryptex hooks.
func recipeStep(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 3 && args[0] == "copy-cryptex" {
		if err := cryptex.CopyTree(ctx, args[1], args[2]); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) == 4 && args[0] == "new-image" {
		size, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return fail(err)
		}
		if err = cryptex.NewImage(ctx, args[1], size, args[3]); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) == 4 && args[0] == "install-cryptex" {
		pre, err := os.OpenRoot(args[1])
		if err != nil {
			return fail(err)
		}
		defer pre.Close()
		if err = cryptex.Install(ctx, pre, args[2], args[3]); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) == 2 && args[0] == "seal" {
		out, err := cryptex.Seal(ctx, args[1])
		if err != nil {
			return fail(err)
		}
		fmt.Println(out)
		return 0
	}
	if len(args) == 3 && args[0] == "cache-manifest" {
		dir, err := os.OpenRoot(args[1])
		if err != nil {
			return fail(err)
		}
		defer dir.Close()
		spec, err := os.ReadFile(args[2])
		if err != nil {
			return fail(err)
		}
		out, err := cryptex.CacheManifest(ctx, dir, spec)
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(out))
		return 0
	}
	if len(args) == 3 && args[0] == "runtime-files" {
		sys, err := os.OpenRoot(args[1])
		if err != nil {
			return fail(err)
		}
		defer sys.Close()
		payload, err := os.OpenRoot(args[2])
		if err != nil {
			return fail(err)
		}
		defer payload.Close()
		hashes, err := programs.RuntimeFiles(ctx, sys, payload)
		if err != nil {
			return fail(err)
		}
		if err = json.NewEncoder(os.Stdout).Encode(hashes); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) == 4 && args[0] == "audit-config" {
		espPath := filepath.Dir(filepath.Dir(filepath.Dir(args[1])))
		if filepath.Clean(args[1]) != filepath.Join(espPath, opencore.Config) {
			return fail(errors.New("expected EFI/OC/config.plist"))
		}
		esp, err := os.OpenRoot(espPath)
		if err != nil {
			return fail(err)
		}
		defer esp.Close()
		recipe, err := os.OpenRoot(args[2])
		if err != nil {
			return fail(err)
		}
		defer recipe.Close()
		var target []byte
		if args[3] != "" {
			target, err = os.ReadFile(args[3])
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fail(err)
			}
		}
		if err = opencore.Audit(ctx, esp, recipe, target); err != nil {
			return fail(err)
		}
		return 0
	}
	return fail(fmt.Errorf("expected recipe-step seal IMAGE or cache-manifest DIRECTORY SPEC"))
}

// follow prints the job's steps and its log until it ends.
func follow(j *work.Job) error {
	names, began := map[work.StepID]string{}, map[work.StepID]time.Time{}
	for batch := range j.Events() {
		for _, e := range batch {
			switch e := e.(type) {
			case work.Began:
				for _, s := range e.Plan.Steps {
					names[s.ID] = s.Name
				}
			case work.Start:
				began[e.Step] = e.At
				fmt.Printf("== %s %s (%s)\n", e.At.Format("15:04:05"), names[e.Step], e.Step)
			case work.End:
				fmt.Printf("== %s %s: %s, %.1f s %s\n", e.At.Format("15:04:05"), names[e.Step], e.State, e.At.Sub(began[e.Step]).Seconds(), e.Note)
			case work.Line:
				fmt.Println(e.Text)
			}
		}
	}
	return j.Wait()
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "hao-assemble:", err)
	if s, ok := err.(*work.Stop); ok {
		fmt.Fprintln(os.Stderr, "  state:", s.Left)
	}
	return 1
}
