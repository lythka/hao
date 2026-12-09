package assemble

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/aot"
)

// stepAOT is the build's own step after the last recipe: the AOT caches made again for the programs recipes signed again.
const stepAOT = "aot caches"

// runtimeRecipes install the hao runtime's payload, with its AOT caches (embedRuntime).
var runtimeRecipes = map[string]bool{"hao-runtime": true, "hao-runtime-fold": true, "hao-runtime-fold-catalog": true}

// refreshAOT makes again, with the System's own generator, the AOT cache of every program aot-list names whose cache
// the runtime would not take: one a recipe signed again after the payload was installed, or one without a cache. Left as
// they were, the first boot makes them (Control Center's alone is 64 MB). The generator is x86_64 (Rosetta on an Apple
// silicon build Mac) and refuses a cache folder below one that is not root's, so it writes into a folder of root's and
// its files are put into the System unchanged; then every cache is looked at again. The survey and the generators run
// on every core.
func (a *assembler) refreshAOT(ctx context.Context, rep *work.Report) error {
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	rep.Phases(3)
	before, err := aot.Look(ctx, rep, sys)
	if err != nil {
		return err
	}
	a.cmd.say(before.Line())
	todo := append(append([]aot.Program{}, before.Stale...), before.Missing...)
	if len(todo) == 0 {
		return nil
	}
	for _, p := range todo {
		a.cmd.say(fmt.Sprintf("AOT cache of %s: %s", p.Path, p.Why))
	}
	if err := a.cmd.run(ctx, "arch", "-x86_64", "/usr/bin/true"); err != nil {
		return &work.Stop{What: "the AOT caches cannot be made on this Mac", Err: err,
			Why: "x86_64 programs do not run here: on a Mac with Apple silicon, Rosetta is not installed",
			Do:  []string{"Install Rosetta (softwareupdate --install-rosetta --agree-to-license), then build again."}}
	}
	scratch, err := rootScratch()
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	mount := a.mounts["system"]
	env := map[string]string{"PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL": "C", "DYLD_LIBRARY_PATH": filepath.Join(mount, aot.Lib)}
	// one generator per core at a time, each its own program's cache; a failure stops none of the others
	rep.PhaseOf("translating", "programs", int64(len(todo)))
	ok := make([]bool, len(todo))
	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, p := range todo {
		g.Go(func() error {
			argv := []string{filepath.Join(mount, aot.Tool), "--aot", "--cache", scratch, "--cpu=baseline", "--", filepath.Join(mount, p.Path)}
			_, err := a.cmd.call(ctx, Call{Argv: argv, Env: env})
			ok[i] = err == nil
			rep.Add(1)
			return nil
		})
	}
	_ = g.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	var made []aot.Program
	var failed []string
	for i, p := range todo {
		if ok[i] {
			made = append(made, p)
		} else {
			failed = append(failed, p.Path)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the System's hao --aot failed for %d programs: %s", len(failed), strings.Join(failed, ", "))
	}
	if err := aot.Install(sys, scratch, made); err != nil {
		return err
	}
	after, err := aot.Look(ctx, rep, sys)
	if err != nil {
		return err
	}
	a.cmd.say(after.Line())
	if len(after.Stale)+len(after.Missing) > 0 {
		left := append(after.Stale, after.Missing...)
		return fmt.Errorf("%d AOT caches are still not the programs' after they were made again: %s (%s)", len(left), left[0].Path, left[0].Why)
	}
	return nil
}

// rootScratch is a new folder of root's whose every parent is root's and writable by no one else but with the sticky
// bit, which is what the generator asks of a cache folder.
func rootScratch() (string, error) {
	parent := "/private/var/tmp"
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		parent = "/private/tmp"
	}
	return os.MkdirTemp(parent, "hao-aot-")
}
