package root

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
)

func (q *assembleRequest) check() error {
	if q == nil {
		return errors.New("no assembly request")
	}
	for name, p := range map[string]string{"kit": q.KitDir, "local": q.LocalDir, "volgroup": q.VolGroup} {
		if p == "" || !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\x00\n") {
			return fmt.Errorf("%s path is not a plain absolute path", name)
		}
	}
	if q.BaseCacheDir != "" {
		if !path.IsAbs(q.BaseCacheDir) || path.Clean(q.BaseCacheDir) != q.BaseCacheDir || strings.ContainsAny(q.BaseCacheDir, "\x00\n") {
			return errors.New("base_cache_dir path is not a plain absolute path")
		}
	}
	for _, k := range q.Finish {
		if !slices.Contains(assemble.FinishKinds, k) {
			return fmt.Errorf("unknown finish kind %q", k)
		}
	}
	if slices.Contains(q.Finish, "firmlinks") && !slices.Contains(q.Finish, "snapshot") {
		return errors.New("firmlinks finish requires snapshot finish")
	}
	return nil
}

// assembler runs work/assemble into an image file LOCAL/target.img inside the root helper.
// It never renders a Disk target; only an image file can be written.
type assembler struct {
	owner    int
	gid      int
	runner   assemble.Runner
	log      func(string)
	progress func(phase string, done, total int64)
	span     func(work.Span)
}

func newAssembler(owner, gid int, runner assemble.Runner) *assembler {
	if runner == nil {
		runner = assemble.System{}
	}
	return &assembler{owner: owner, gid: gid, runner: runner}
}

func (a *assembler) say(s string) {
	if a.log != nil {
		a.log(s)
	}
}

func (a *assembler) stepProgress(phase string, done, total int64) {
	if a.progress != nil {
		a.progress(phase, done, total)
	}
}

func (a *assembler) recordSpan(s work.Span) {
	if a.span != nil {
		a.span(s)
	}
}

func (a *assembler) make(ctx context.Context, q *assembleRequest) error {
	if err := q.check(); err != nil {
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	// Hand back ownership of LOCAL (same filesystem only, never crossing a mount or following a link) on exit so the
	// invoking user can bundle target.img, read build.json, and remove temporary work files after success or failure.
	if a.owner > 0 {
		defer chownTree(q.LocalDir, a.owner, a.gid, os.Lchown)
		if q.BaseCacheDir != "" {
			defer chownTree(q.BaseCacheDir, a.owner, a.gid, os.Lchown)
		}
	}
	// Check that volgroup (and optional base-image cache) cannot be altered by another user before root uses them.
	if err := files.OthersCanChange(ctx, q.VolGroup, true); err != nil {
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	if q.BaseCacheDir != "" {
		if err := files.OthersCanChange(ctx, q.BaseCacheDir, true); err != nil {
			return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
		}
	}
	kit, err := assemble.ReadKit(q.KitDir)
	if err != nil {
		return &work.Stop{What: "the installation files could not be read", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}

	var made *assemble.Local
	stagePlan := work.Plan{Title: "Preparing installation files", Steps: []work.Step{{ID: "stage", Name: "Preparing installation files"}}}
	stageJob := work.Begin(ctx, stagePlan, func(r *work.Run) error {
		return r.Step("stage", func(sctx context.Context, rep *work.Report) (err error) {
			made, err = assemble.Staging{Kit: kit, Local: q.LocalDir, Runner: a.runner}.Stage(context.WithoutCancel(sctx), rep)
			return err
		})
	})
	var stageStart time.Time
	for batch := range stageJob.Events() {
		for _, ev := range batch {
			switch e := ev.(type) {
			case work.Start:
				stageStart = e.At
			case work.End:
				a.recordSpan(work.Span{Substep: "stage", State: e.State, Start: stageStart, At: e.At, Metrics: e.Metrics})
			case work.Line:
				a.say(e.Text)
			}
		}
	}
	if err := stageJob.Wait(); err != nil {
		return err
	}

	// Render strictly for an image target (never a physical disk).
	cfg, err := kit.Render(assemble.Rendering{
		Local:          made.Dir,
		Finish:         q.Finish,
		NoCryptexCache: true,
	})
	if err != nil {
		return &work.Stop{What: "the image configuration could not be prepared", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	if err := cfg.WriteConfig(filepath.Join(made.Dir, "config.json")); err != nil {
		return &work.Stop{What: "the image configuration could not be written", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}

	b := &assemble.Build{
		Config:       cfg,
		Runner:       a.runner,
		CheckKit:     made.CheckKit,
		Environ:      made.Environ,
		VolGroup:     q.VolGroup,
		BaseCacheDir: q.BaseCacheDir,
	}
	plan, err := b.Plan()
	if err != nil {
		return err
	}
	totalSteps := int64(len(plan.Steps))
	var doneSteps int64
	starts := map[work.StepID]time.Time{}
	job := work.Begin(ctx, plan, b.Run)
	for batch := range job.Events() {
		for _, ev := range batch {
			switch e := ev.(type) {
			case work.Start:
				starts[e.Step] = e.At
				a.stepProgress(string(e.Step), doneSteps, totalSteps)
				a.say("step: " + string(e.Step))
			case work.End:
				doneSteps++
				a.stepProgress(string(e.Step), doneSteps, totalSteps)
				a.recordSpan(work.Span{Substep: string(e.Step), State: e.State, Start: starts[e.Step], At: e.At, Metrics: e.Metrics})
			case work.Line:
				a.say(e.Text)
			}
		}
	}
	if err := job.Wait(); err != nil {
		return err
	}
	return nil
}

// chownTree sets UID:GID on ROOT and every entry below it on the same filesystem device, without following symlinks or
// crossing into mounted volumes (in case a failed run left a mount behind).
func chownTree(root string, uid, gid int, lchown func(string, int, int) error) {
	top, err := os.Lstat(root)
	if err != nil {
		return
	}
	topStat, ok := top.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	topDev := topStat.Dev
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, lerr := os.Lstat(p)
		if lerr != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Dev != topDev {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		_ = lchown(p, uid, gid)
		return nil
	})
}
