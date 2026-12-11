package assemble

import (
	"context"
	"path/filepath"
	"time"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/work"
	root "github.com/lythka/hao/internal/disk/priv"
	"github.com/lythka/hao/internal/image/kit/files"
	"github.com/lythka/hao/internal/plan/jobs"
)

// RunPrivileged executes a validated root-helper image assembly request, staging the kit locally,
// rendering strictly for an image target, and streaming progress/spans back through hooks.
// cmd/hao-app registers this callback with root.SetAssembleHandler before root.Handle().
func RunPrivileged(ctx context.Context, req diskio.AssembleRequest, hooks root.AssembleHooks) error {
	return runPrivilegedWith(ctx, req, System{}, hooks)
}

func runPrivilegedWith(ctx context.Context, req diskio.AssembleRequest, runner Runner, hooks root.AssembleHooks) error {
	if runner == nil {
		runner = System{}
	}
	say := func(s string) {
		if hooks.Say != nil {
			hooks.Say(s)
		}
	}
	stepProgress := func(phase string, done, total int64) {
		if hooks.Progress != nil {
			hooks.Progress(phase, done, total)
		}
	}
	recordSpan := func(s work.Span) {
		if hooks.Span != nil {
			hooks.Span(s)
		}
	}

	// Check that volgroup (and optional base-image cache) cannot be altered by another user before root uses them.
	if err := files.OthersCanChange(ctx, req.VolGroup, true); err != nil {
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	if req.BaseCacheDir != "" {
		if err := files.OthersCanChange(ctx, req.BaseCacheDir, true); err != nil {
			return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
		}
	}
	kit, err := ReadKit(req.KitDir)
	if err != nil {
		return &work.Stop{What: "the installation files could not be read", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}

	var made *Local
	stagePlan := work.Plan{Title: "Preparing installation files", Steps: []work.Step{{ID: "stage", Name: "Preparing installation files"}}}
	stageJob := jobs.Begin(ctx, stagePlan, func(r *jobs.Run) error {
		return r.Step("stage", func(sctx context.Context, rep *work.Report) (err error) {
			made, err = Staging{Kit: kit, Local: req.LocalDir, Runner: runner}.Stage(context.WithoutCancel(sctx), rep)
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
				recordSpan(work.Span{Substep: "stage", State: e.State, Start: stageStart, At: e.At, Metrics: e.Metrics})
			case work.Line:
				say(e.Text)
			}
		}
	}
	if err := stageJob.Wait(); err != nil {
		return err
	}

	// Render strictly for an image target (never a physical disk).
	cfg, err := kit.Render(Rendering{
		Local:          made.Dir,
		Finish:         req.Finish,
		NoCryptexCache: true,
	})
	if err != nil {
		return &work.Stop{What: "the image configuration could not be prepared", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	if err := cfg.WriteConfig(filepath.Join(made.Dir, "config.json")); err != nil {
		return &work.Stop{What: "the image configuration could not be written", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}

	b := &Build{
		Config:       cfg,
		Runner:       runner,
		CheckKit:     made.CheckKit,
		Environ:      made.Environ,
		VolGroup:     req.VolGroup,
		BaseCacheDir: req.BaseCacheDir,
	}
	plan, err := b.Plan()
	if err != nil {
		return err
	}
	totalSteps := int64(len(plan.Steps))
	var doneSteps int64
	starts := map[work.StepID]time.Time{}
	job := jobs.Begin(ctx, plan, b.Run)
	for batch := range job.Events() {
		for _, ev := range batch {
			switch e := ev.(type) {
			case work.Start:
				starts[e.Step] = e.At
				stepProgress(string(e.Step), doneSteps, totalSteps)
				say("step: " + string(e.Step))
			case work.End:
				doneSteps++
				stepProgress(string(e.Step), doneSteps, totalSteps)
				recordSpan(work.Span{Substep: string(e.Step), State: e.State, Start: starts[e.Step], At: e.At, Metrics: e.Metrics})
			case work.Line:
				say(e.Text)
			}
		}
	}
	return job.Wait()
}
