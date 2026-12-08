package engine

import (
	"context"
	"fmt"
	"time"
)

// Job is one create-installer run: what the questions decided.
type Job struct {
	Release  *Release
	Choice   Choice
	Drive    Drive
	Identity Identity // the drive as it was when the user confirmed it
	Minimum  int64
}

// Runner makes the installer. Steps names its steps for the progress list before anything runs. It reports in
// hao's own events (the --log json vocabulary, progress.py's interface), so a recording of the real hao and a Go
// runner drive the same screen:
//
//	step.start {step, index, of}     a step begins (index from 1)
//	task.start {text}                what the step is on now
//	progress   {done, total, unit}   the step's progress (fetch.progress and install.progress too)
//	item       {text, ok}            one thing finished: a file checked, a part made
//	backend.output {text}            a tool's own output, for the log
//	step.end   {step, index, ok, text}
type Runner interface {
	Steps() []string
	Run(ctx context.Context, job Job, emit func(Ev)) error
}

// Stop is a run that stopped safely: what happened, what was left as it was, and what the user can do.
type Stop struct {
	What, Untouched string
	Options         []string
}

func (s *Stop) Error() string { return s.What }

// CreateSteps are create-installer's steps (installer.py [1/3] [2/3] [3/3]).
var CreateSteps = []string{"Erase the drive", "Download", "Prepare", "Build and write"}

// DryRun reports each step without doing it.
type DryRun struct{}

func (DryRun) Steps() []string { return CreateSteps }

func (DryRun) Run(_ context.Context, job Job, emit func(Ev)) error {
	for i, s := range CreateSteps {
		emit(stepStart(i))
		note := "not run: dry run"
		if i == 0 {
			note = "would erase " + job.Drive.Label()
		}
		emit(NewEv("backend.output", "text", s+": "+note))
		emit(stepEnd(i, note))
	}
	return nil
}

func stepStart(i int) Ev {
	return NewEv("step.start", "step", CreateSteps[i], "index", i+1, "of", len(CreateSteps))
}

func stepEnd(i int, text string) Ev {
	return NewEv("step.end", "step", CreateSteps[i], "index", i+1, "of", len(CreateSteps), "ok", true, "text", text)
}

// Demo walks the steps with made-up progress over the release's real file names, for looking at the screens; it
// touches nothing. The header says demo the whole time.
type Demo struct{ Tick time.Duration }

func (Demo) Steps() []string { return CreateSteps }

func (d Demo) Run(ctx context.Context, job Job, emit func(Ev)) error {
	tick := d.Tick
	if tick == 0 {
		tick = 40 * time.Millisecond
	}
	wait := func(s string) error {
		select {
		case <-ctx.Done():
			return &Stop{What: "stopped at " + s, Untouched: "nothing was erased in the demo"}
		case <-time.After(tick):
			return nil
		}
	}
	r := job.Release
	// Erase.
	emit(stepStart(0))
	for _, l := range []string{"diskutil eraseDisk JHFS+ HAO GPT /dev/" + job.Drive.ID, "Started erase on " + job.Drive.ID,
		"Creating the partition map", "Formatting " + job.Drive.ID + "s2 as Mac OS Extended (Journaled) with name HAO", "Finished erase on " + job.Drive.ID} {
		if err := wait(CreateSteps[0]); err != nil {
			return err
		}
		emit(NewEv("backend.output", "text", l))
	}
	emit(stepEnd(0, job.Drive.ID+" erased: GPT, Mac OS Extended"))
	// Download: the release's own files, each checked.
	emit(stepStart(1))
	var files []Download
	var total int64
	if r != nil {
		for _, dl := range r.Downloads {
			if !bool(dl.Stream) {
				files = append(files, dl)
				total += dl.Size
			}
		}
	}
	var done int64
	for i, f := range files {
		emit(NewEv("task.start", "text", fmt.Sprintf("%d of %d · %s", i+1, len(files), f.Name)))
		chunks := int(min(24, max(1, f.Size/60_000_000)))
		for c := 1; c <= chunks; c++ {
			if err := wait(CreateSteps[1]); err != nil {
				return err
			}
			// A rate that drifts, as a real connection does.
			emit(NewEv("progress", "done", done+f.Size*int64(c)/int64(chunks), "total", total))
		}
		done += f.Size
		sha := f.SHA256
		if len(sha) > 12 {
			sha = sha[:12]
		}
		emit(NewEv("item", "text", fmt.Sprintf("%s  %s  sha256 %s ok", f.Name, HumanSize(f.Size), sha), "ok", true))
	}
	emit(stepEnd(1, fmt.Sprintf("%d files, %s, every sha256 matched", len(files), HumanSize(total))))
	// Prepare: the parts made on this Mac from Apple's own files.
	emit(stepStart(2))
	var made []MadeOnMac
	if r != nil {
		made = r.MadeOnMac
	}
	for i, m := range made {
		emit(NewEv("task.start", "text", fmt.Sprintf("%d of %d · %s", i+1, len(made), m.Row)))
		for k := 0; k < 3; k++ {
			if err := wait(CreateSteps[2]); err != nil {
				return err
			}
			emit(NewEv("progress", "done", int64(i*3+k+1), "total", int64(len(made)*3)))
		}
		emit(NewEv("item", "text", "made "+m.Row+" from "+m.Producer, "ok", true))
	}
	emit(stepEnd(2, fmt.Sprintf("%d parts made from Apple's files", len(made))))
	// Build and write.
	emit(stepStart(3))
	const write = int64(30_500_000_000)
	for n := int64(1); n <= 40; n++ {
		if err := wait(CreateSteps[3]); err != nil {
			return err
		}
		emit(NewEv("progress", "done", write*n/40, "total", write))
		if n%8 == 0 {
			emit(NewEv("item", "text", fmt.Sprintf("writing the kit to HAO: %s of %s", HumanSize(write*n/40), HumanSize(write)), "ok", true))
		}
	}
	emit(NewEv("item", "text", "OpenCore and the Recovery on HAOBOOT; hao and the kit on HAO", "ok", true))
	emit(stepEnd(3, "OpenCore, the Recovery and the kit written"))
	return nil
}

// NoHao is the runner when no hao was found to erase and write the drive: it stops before anything is erased.
type NoHao struct{}

func (NoHao) Steps() []string { return CreateSteps }

func (NoHao) Run(context.Context, Job, func(Ev)) error {
	return &Stop{What: "hao is not here to make the drive",
		Untouched: "nothing was erased, downloaded or written",
		Options:   []string{"start the app with the command on the release page: it brings hao with it", "look at every step first with --dry-run"}}
}
