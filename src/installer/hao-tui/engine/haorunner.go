package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// HaoCreate is the real installer run: `hao create-installer diskN --confirm diskN ... --log json`, streamed. The
// app has asked every question already (the Mac, the drive, the typed name, the drive checked again), so hao asks
// nothing; its events drive the same screen the demo does. Erasing, downloading and writing stay hao's.
type HaoCreate struct {
	Hao      Hao
	Release  string        // the release.json the app read
	Unsigned bool          // hao is a checkout and the release has no signature: it must be told (UnsignedFlag)
	Bundle   func() string // a built image to put on the drive instead of the installation files, or ""
	Image    string        // write a USB installer image into this file instead of a drive: nothing is erased
	Cache    string        // the download cache, when not hao's default
	Shared   string        // the shared cache, "rebuilt" or "stock"; hao's default when empty
}

// Steps: the erase hao does first, then its three steps (installer.py STEPS: Download, Prepare, Build).
func (HaoCreate) Steps() []string { return CreateSteps }

// Args is the command for JOB, as hao is run (without --log json).
func (r HaoCreate) Args(job Job) []string {
	a := []string{"create-installer", job.Drive.ID, "--confirm", job.Drive.ID}
	if r.Image != "" {
		a = []string{"create-installer", "--image", r.Image}
	}
	switch job.Choice.Kind {
	case "model":
		a = append(a, "--model", job.Choice.Model)
	case "generic":
		a = append(a, "--profile", job.Choice.Model)
	case "other":
		a = append(a, "--model", job.Choice.Model, "--unproven")
	}
	if r.Release != "" {
		a = append(a, "--release", r.Release)
	}
	if r.Unsigned {
		a = append(a, "--unsigned")
	}
	if r.Cache != "" {
		a = append(a, "--cache", r.Cache)
	}
	if r.Shared != "" {
		a = append(a, "--shared-cache", r.Shared)
	}
	if r.Bundle != nil {
		if b := r.Bundle(); b != "" {
			a = append(a, "--bundle", b)
		}
	}
	return a
}

// Authorize is the one moment hao needs the terminal: sudo asks for the administrator password, which hao's own
// sudo then finds current (admin.Authorization). The app hands the terminal over for that prompt only. An image file
// needs it too: hao prepares the installer's startup files as root.
func (HaoCreate) Authorize() *exec.Cmd {
	return exec.Command("/usr/bin/sudo", "-v", "-p", "Administrator password (hao erases and writes the drive): ")
}

// Run streams hao and maps its events onto the four steps: hao's erase notes (stick.step) belong to the first, its
// step N to step N+1. hao's run.end decides: a failure stops with hao's own words.
func (r HaoCreate) Run(ctx context.Context, job Job, emit func(Ev)) error {
	emit(stepStart(0))
	erased := false
	for e := range r.Hao.Stream(ctx, r.Args(job)...) {
		switch e.Name() {
		case "step.start":
			if !erased {
				erased = true
				emit(stepEnd(0, "the drive is erased and laid out"))
			}
			e = cloneEv(e)
			e["index"] = float64(e.Int("index") + 1)
			e["of"] = float64(len(CreateSteps))
			emit(e)
		case "step.end":
			e = cloneEv(e)
			e["index"] = float64(e.Int("index") + 1)
			emit(e)
		case "text":
			emit(NewEv("backend.output", "text", e.Str("text")))
		case "run.end":
			if ok, _ := e["ok"].(bool); ok {
				return nil
			}
			return StopOf(e)
		default:
			emit(e)
		}
	}
	if err := ctx.Err(); err != nil {
		return &Stop{What: "stopped", Untouched: "hao was stopped; what it had written stays as it was"}
	}
	return &Stop{What: "hao stopped without saying why"}
}

// UnsignedFlag reports whether hao under TOP needs --unsigned for the release file: a checkout (it has a .git) and no
// signature beside the file. A release's own hao refuses the flag and decides from its signed waiver list itself.
func UnsignedFlag(top, release string) bool {
	if _, err := os.Stat(filepath.Join(top, ".git")); err != nil {
		return false
	}
	_, err := os.Stat(release + ".sig")
	return err != nil
}

func cloneEv(e Ev) Ev {
	out := Ev{}
	for k, v := range e {
		out[k] = v
	}
	return out
}

// StopOf is hao's failed run.end as a Stop: what happened, what it left alone, what to do.
func StopOf(e Ev) *Stop {
	s := &Stop{What: e.Str("what"), Untouched: e.Str("untouched"), Options: e.List("options")}
	if s.What == "" {
		s.What = e.Line()
	}
	if c := e.Str("cause"); c != "" {
		s.What += ": " + c
	}
	return s
}
