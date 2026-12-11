package replay

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
	"github.com/lythka/hao/internal/plan/sys"
)

// installerPlan is the plan of the smallest release that has every kind of step.
func installerPlan(t *testing.T) work.Plan {
	t.Helper()
	top := filepath.Join("..", "..", "..", "..", "..") // the hao tree, for its step names and weights
	r := &engine.Release{Downloads: []engine.Download{{Row: "ipsw_27_0", Name: "Restore.ipsw", Size: 25_595_954_706}, {Row: "installer", Name: "InstallAssistant.pkg", Size: 18_388_869_343}}}
	for _, row := range []string{"golden_gate_userspace", "darwin27_kernel", "tahoe_basesystem", "tahoe_kmutil", "oclp_hardware", "hao_runtime", "live_text_framework"} {
		r.MadeOnMac = append(r.MadeOnMac, engine.MadeOnMac{Row: row})
	}
	return jobs.InstallerPlan(r, engine.LoadData(top), false)
}

func run(t *testing.T, o Options, answer func(*work.Ask)) (*jobs.Board, error) {
	t.Helper()
	p := installerPlan(t)
	j := jobs.Begin(context.Background(), p, Work(p, o))
	var b jobs.Board
	for batch := range j.Events() {
		for _, e := range batch {
			if a, ok := e.(*work.Ask); ok {
				answer(a)
				continue
			}
			b.Apply(e)
		}
	}
	return &b, j.Wait()
}

func TestAReplayedRunFillsEveryLayer(t *testing.T) {
	b, err := run(t, Options{Speed: 1e6}, nil)
	if err != nil || b.Fraction() != 1 {
		t.Fatalf("%v, filled %v", err, b.Fraction())
	}
	// Every step is in a layer of the plan. Layers without steps (the Intel frameworks, the first-start caches) are carried
	// as their downloads bring them.
	for _, s := range b.Steps("") {
		if !slices.ContainsFunc(jobs.InstallerLayers, func(l work.Layer) bool { return l.ID == s.Layer }) {
			t.Errorf("%s is in no layer", s.Name)
		}
	}
	for _, l := range b.Layers() {
		if l.State != work.Done || l.Fraction != 1 {
			t.Errorf("%s: %s, %v", l.Name, l.State, l.Fraction)
		}
	}
	for _, s := range b.Steps("") {
		if s.Name == "" || s.Doing == "" || s.Weight <= 0 {
			t.Errorf("a step the screen cannot describe: %+v", s.Step)
		}
	}
}

func TestAWrongPasswordIsAskedAgain(t *testing.T) {
	var wrong []string
	b, err := run(t, Options{Speed: 1e6, Password: "right", Have: true}, func(a *work.Ask) {
		wrong = append(wrong, a.Wrong)
		if len(wrong) == 1 {
			a.Answer([]byte("nope"))
		} else {
			a.Answer([]byte("right"))
		}
	})
	if err != nil || len(wrong) != 2 || wrong[0] != "" || wrong[1] == "" {
		t.Fatalf("%v, asked %q", err, wrong)
	}
	if s := b.Step(jobs.GetStep("Restore.ipsw")); s.State != work.Kept {
		t.Errorf("a download already here: %s", s.State)
	}
}

func TestAFailureStopsInItsLayer(t *testing.T) {
	b, err := run(t, Options{Speed: 1e6, FailAt: jobs.MakeStep("oclp_hardware")}, nil)
	var stop *work.Stop
	if !errors.As(err, &stop) || stop.Left == "" || len(stop.Do) == 0 {
		t.Fatalf("not in a person's words: %v", err)
	}
	for _, l := range b.Layers() {
		if want := l.ID == jobs.LayerGraphics; want != (l.State == work.Failed) {
			t.Errorf("%s: %s", l.Name, l.State)
		}
	}
}

// The plan of a real release, when one is given: HAO_RELEASE_JSON=…/release.json go test -run RealRelease -v
func TestRealRelease(t *testing.T) {
	path := os.Getenv("HAO_RELEASE_JSON")
	if path == "" {
		t.Skip("HAO_RELEASE_JSON is not set")
	}
	r, err := engine.LoadRelease(path)
	if err != nil {
		t.Fatal(err)
	}
	p := jobs.InstallerPlan(r, engine.LoadData(filepath.Join("..", "..", "..", "..", "..")), true)
	for _, l := range p.Layers {
		t.Log(l.Name, "·", l.Source)
		for _, s := range p.Steps {
			if s.Layer == l.ID {
				t.Logf("    %-40s %-44s %6.2f min", s.ID, s.Name, s.Weight)
			}
		}
	}
}

func TestEventsAreAMomentOfTheRun(t *testing.T) {
	p, from := installerPlan(t), time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	sizes := map[work.StepID]int64{jobs.GetStep("Restore.ipsw"): 25_595_954_706, jobs.GetStep("InstallAssistant.pkg"): 18_388_869_343}
	at := func(o Options, f float64) *jobs.Board {
		o.Sizes = sizes
		var b jobs.Board
		for _, e := range Events(p, o, from, f) {
			b.Apply(e)
		}
		return &b
	}
	if f := at(Options{}, 0.35).Fraction(); f < 0.35 || f > 0.37 {
		t.Errorf("stopped at %v", f)
	}
	if b := at(Options{}, 1); !b.Finished || b.Err != nil || b.Fraction() != 1 {
		t.Errorf("the whole run: %v, %v", b.Fraction(), b.Err)
	}
	if b := at(Options{FailAt: jobs.MakeStep("oclp_hardware"), Have: true}, 1); b.Err == nil || b.Step(jobs.GetStep("Restore.ipsw")).State != work.Kept {
		t.Errorf("a failure: %v", b.Err)
	}
}

func TestACheckBeforeAStepFailsIt(t *testing.T) {
	no := &work.Stop{What: "another drive"}
	b, err := run(t, Options{Speed: 1e6, Before: map[work.StepID]func(context.Context) error{jobs.StepErase: func(context.Context) error { return no }}}, nil)
	if !errors.Is(err, no) || b.Step(jobs.StepErase).State != work.Failed || b.Step(jobs.StepPlace).State != work.Waiting {
		t.Errorf("%v, the erase step %s", err, b.Step(jobs.StepErase).State)
	}
}
