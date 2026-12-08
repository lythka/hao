package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Golden files are written again with: go test ./tui -run Golden -update

// moments are the installer's job as its events tell it at some points.
func moments(p work.Plan) map[string][]work.Event {
	began := work.Began{Plan: p, At: noon.Add(-10 * time.Minute)}
	get, drivers := work.GetStep("Restore.ipsw"), work.MakeStep("tahoe_kmutil")
	ended := func(state work.State, until work.StepID) []work.Event {
		out, at := []work.Event{began}, began.At
		for _, s := range p.Steps {
			if s.ID == until {
				break
			}
			at = at.Add(30 * time.Second)
			out = append(out, work.Start{Step: s.ID, At: at}, work.End{Step: s.ID, State: state, At: at.Add(30 * time.Second)})
		}
		return out
	}
	err := &work.Stop{What: "Intel drivers, tools, Recovery could not be made", Why: "a file in it is damaged", Left: "the USB drive is erased and holds no installer",
		Do: []string{"try again: what is done is kept", "make a report if it fails again"}}
	count := func(id work.StepID, f float64) []work.Event {
		const total = 25_595_954_706
		return []work.Event{work.Start{Step: id, At: began.At}, work.Progress{Step: id, Phase: "downloading", Item: "Restore.ipsw", Done: 0, Total: total, At: noon.Add(-10 * time.Second)},
			work.Progress{Step: id, Phase: "downloading", Item: "Restore.ipsw", Done: int64(f * total), Total: total, Fraction: f, At: noon}}
	}
	return map[string][]work.Event{
		"0":         {began},
		"37":        append([]work.Event{began}, count(get, 0.37)...),
		"100":       append(ended(work.Done, ""), work.Finished{At: noon}),
		"kept":      ended(work.Kept, work.StepErase),
		"uncounted": append(ended(work.Done, drivers), work.Start{Step: drivers, At: noon.Add(-577 * time.Second)}),
		"failed":    append(ended(work.Done, drivers), work.Start{Step: drivers, At: noon}, work.End{Step: drivers, State: work.Failed, Err: err, At: noon}, work.Finished{Err: err, At: noon}),
	}
}

func TestGoldenStack(t *testing.T) {
	task := newFake().Make(Choices{}, work.Target{})
	for name, events := range moments(task.Plan) {
		for _, plain := range []bool{false, true} {
			for _, v := range []view{bySize, byOrder} {
				look := name
				if plain {
					look += "-no-colour"
				}
				t.Run(fmt.Sprintf("%s-%s", look, strings.ReplaceAll(v.name(), " ", "-")), func(t *testing.T) {
					a := start(t, newFake(), func(o *Options) { o.NoColor = plain })
					a.m.Show(task, events)
					r := a.m.run
					sc := r.scene(a.m)
					sc.v, sc.spin, sc.now, sc.at = v, "*", noon, 2
					out, _ := r.stack.render(&a.m.look, sc, 60, 40)
					golden.RequireEqual(t, strings.Join(out, "\n"))
				})
			}
		}
	}
}

// An uncounted step fills nothing, whatever time passes.
func TestUncountedWorkHasNoPercentage(t *testing.T) {
	task := newFake().Make(Choices{}, work.Target{})
	a := start(t, newFake())
	a.m.Show(task, moments(task.Plan)["uncounted"])
	before := a.m.run.board.Fraction()
	a.m.clock = noon.Add(time.Hour)
	ks := a.m.run.bricks()
	k := ks[slices.IndexFunc(ks, func(k brick) bool { return k.ID == work.LayerDrivers })]
	if k.cond != condMaking || strings.Contains(ansi.Strip(k.styledWord(&a.m.look, a.m.clock)), "%") || a.m.run.board.Fraction() != before || !a.m.waiting() {
		t.Error(a.screen())
	}
	a.send(tea.WindowSizeMsg{Width: 156, Height: 41})
	a.press("right")
	a.wants("1 h 9 min")
}

func both(t *testing.T, a *app) {
	t.Helper()
	for _, s := range [][2]int{{80, 24}, {120, 36}, {156, 41}} {
		t.Run(fmt.Sprintf("%dx%d", s[0], s[1]), func(t *testing.T) {
			a.send(tea.WindowSizeMsg{Width: s[0], Height: s[1]})
			golden.RequireEqual(t, a.screen())
		})
	}
}

func TestGoldenStages(t *testing.T) {
	t.Run("mac", func(t *testing.T) { both(t, start(t, newFake())) })
	t.Run("drive", func(t *testing.T) {
		a := start(t, newFake())
		a.press("enter")
		a.until("read", func() bool { return !a.m.make.scanning })
		both(t, a)
	})
	t.Run("no-drive", func(t *testing.T) {
		f := newFake()
		f.mac = engine.FakeMac("disk0")
		a := start(t, f)
		a.press("enter")
		a.until("read", func() bool { return !a.m.make.scanning })
		both(t, a)
	})
	t.Run("plan", func(t *testing.T) { a := start(t, newFake()); a.toPlan(); both(t, a) })
	t.Run("plan-problem", func(t *testing.T) {
		f := newFake()
		f.checks = []engine.Check{{Name: "disk", State: engine.Fail, Detail: "12.0 GB free; about 72.0 GB needed", Fix: "free about 60.0 GB, then check again"}}
		a := start(t, f)
		a.toPlan()
		both(t, a)
	})
	task := newFake().Make(Choices{}, work.Target{})
	for name, m := range map[string]string{"make": "37", "make-uncounted": "uncounted", "done": "100", "failed": "failed"} {
		t.Run(name, func(t *testing.T) {
			a := start(t, newFake())
			a.m.Show(task, moments(task.Plan)[m])
			both(t, a)
		})
	}
	t.Run("paused", func(t *testing.T) {
		a := start(t, newFake())
		get := work.GetStep("Restore.ipsw")
		a.m.Show(task, append(moments(task.Plan)["37"], work.Held{Step: get, State: work.Paused, At: noon}))
		both(t, a)
	})
	t.Run("download-failed", func(t *testing.T) {
		a := start(t, newFake())
		get := work.GetStep("Restore.ipsw")
		a.m.Show(task, append(moments(task.Plan)["37"], work.Held{Step: get, State: work.Failed, At: noon,
			Err: &work.Stop{What: "macOS 27 could not be downloaded", Why: "no server gave the pinned file", Left: "what has arrived is kept", Do: []string{"try it again"}}}))
		both(t, a)
	})
	t.Run("log", func(t *testing.T) {
		a := start(t, newFake())
		a.m.Show(task, moments(task.Plan)["failed"])
		a.press("l")
		both(t, a)
	})
	t.Run("images", func(t *testing.T) {
		a := start(t, newFake())
		a.press("2")
		a.until("read", func() bool { return !a.m.images.loading })
		both(t, a)
	})
	t.Run("configure", func(t *testing.T) {
		a := start(t, newFake(), func(o *Options) { o.For = "MacBookPro9,2" })
		a.press("4")
		a.until("read", func() bool { return !a.m.configure.loading })
		both(t, a)
	})
	t.Run("configure-theme", func(t *testing.T) {
		a := start(t, newFake())
		a.press("4", "down", "down")
		a.until("read", func() bool { return !a.m.configure.loading })
		both(t, a)
	})
	t.Run("update", func(t *testing.T) {
		a := start(t, newFake())
		a.press("5")
		a.until("asked", func() bool { return !a.m.updates.asking })
		both(t, a)
	})
	t.Run("update-newer", func(t *testing.T) {
		f := newFake()
		f.newer = &Newer{Version: "v0.0.2", Size: 12e6}
		a := start(t, f)
		a.press("5", "down")
		a.until("asked", func() bool { return !a.m.updates.asking })
		both(t, a)
	})
	t.Run("images-actions", func(t *testing.T) {
		a := start(t, newFake())
		a.press("2")
		a.until("read", func() bool { return !a.m.images.loading })
		a.press("enter")
		both(t, a)
	})
	t.Run("netboot", func(t *testing.T) {
		a := start(t, newFake())
		a.press("3")
		a.until("read", func() bool { return !a.m.netboot.loading && !a.m.images.loading })
		both(t, a)
	})
}

func TestGoldenDialogs(t *testing.T) {
	ask := func(wrong string) *dialog.Password {
		return dialog.NewPassword(&work.Ask{Title: "Administrator password", Text: "hao erases the drive and prepares its startup files", Wrong: wrong})
	}
	for name, open := range map[string]func(a *app){
		"erase":       func(a *app) { a.toPlan(); a.press("enter") },
		"erase-wrong": func(a *app) { a.toPlan(); a.press("enter", "disk5", "enter") },
		"erase-checking": func(a *app) {
			a.toPlan()
			a.press("enter", "disk4")
			a.m.dialog.Top().(*dialog.Typed).Busy("Checking the drive again")
		},
		"erase-refused": func(a *app) {
			a.toPlan()
			a.press("enter")
			a.f.swapped = true
			a.press("disk4", "enter")
			a.until("refused", func() bool { return a.shows("may not be erased") })
		},
		"password":       func(a *app) { a.m.dialog.Push(ask("")); a.press("hunter2") },
		"password-wrong": func(a *app) { a.m.dialog.Push(ask("that password was not accepted")) },
		"leave": func(a *app) {
			task := a.f.Make(Choices{}, work.Target{})
			a.m.Show(task, moments(task.Plan)["37"])
			a.press("q")
		},
		"leave-stopping": func(a *app) {
			task := a.f.Make(Choices{}, work.Target{})
			a.m.Show(task, moments(task.Plan)["37"])
			a.press("q")
			a.m.dialog.Top().(*dialog.Confirm).Busy("Stopping. hao cleans up first; this can take up to a minute.")
		},
		"yes-no": func(a *app) {
			a.m.ask(&work.Ask{Kind: work.AskYesNo, Title: "Does the MacBook Pro show 472 913?", Text: "If the digits are not the same, answer no."})
		},
		"find":          func(a *app) { a.press("ctrl+k") },
		"find-filtered": func(a *app) { a.press("ctrl+k", "the") },
		"theme":         func(a *app) { a.press("4", "down", "down", "enter") },
		"mac":           func(a *app) { a.press("4", "enter") },
		"release":       func(a *app) { a.press("5", "enter") },
		"licences":      func(a *app) { a.press("5", "down", "down", "down", "down", "enter") },
		"build-mac":     func(a *app) { a.press("2"); a.until("read", func() bool { return !a.m.images.loading }); a.press("n") },
		"help":          func(a *app) { a.press("?") },
		"model":         func(a *app) { a.press("down", "enter") },
	} {
		t.Run(name, func(t *testing.T) {
			a := start(t, newFake())
			a.send(tea.WindowSizeMsg{Width: 80, Height: 24})
			open(a)
			golden.RequireEqual(t, a.screen())
		})
	}
}

// The real cursor stands where the text goes, in every field.
func TestCursorIsInTheField(t *testing.T) {
	a := start(t, newFake())
	a.toPlan()
	a.press("enter", "dis")
	for _, s := range [][2]int{{80, 24}, {156, 41}} {
		a.send(tea.WindowSizeMsg{Width: s[0], Height: s[1]})
		c := a.m.View().Cursor
		if c == nil {
			t.Fatal("no cursor")
		}
		if row := strings.Split(a.screen(), "\n")[c.Y]; ansi.Cut(row, c.X-5, c.X) != "> dis" {
			t.Errorf("%v: the cursor is at %d in %q", s, c.X, row)
		}
	}
	a.press("esc", "ctrl+k", "re")
	c := a.m.View().Cursor
	if row := strings.Split(a.screen(), "\n")[c.Y]; ansi.Cut(row, c.X-4, c.X) != "> re" {
		t.Errorf("the cursor is at %d in %q", c.X, row)
	}
}

// Colour is never the only sign: a theme changes no letter.
func TestThemesChangeOnlyColour(t *testing.T) {
	task := newFake().Make(Choices{}, work.Target{})
	want := ""
	for _, th := range theme.All() {
		a := start(t, newFake(), func(o *Options) { o.NoColor, o.Theme = false, th })
		a.send(tea.WindowSizeMsg{Width: 99, Height: 30}) // no menu column: its foot names the theme
		a.m.Show(task, moments(task.Plan)["37"])
		if got := a.screen(); want == "" {
			want = got
		} else if got != want {
			t.Errorf("%s draws other characters", th.ID)
		}
	}
}
