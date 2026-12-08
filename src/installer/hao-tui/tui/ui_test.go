package tui

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

func TestMakeFlowFromTheFirstQuestionToTheEnd(t *testing.T) {
	a := start(t, newFake())
	a.wants("Which Mac will run macOS 27?", "MacBook Pro (13-inch, Mid 2012)", "tested")
	a.press("down")
	a.wants("not tested")
	a.press("up", "enter")
	a.until("read", func() bool { return !a.m.make.scanning })
	a.wants("Which USB drive?", "SanDisk Ultra  62 GB", "at least 60 GB", "it is erased", "Cannot be used", "16 GB, needs 60 GB")
	if a.shows("disk0") || a.shows("APPLE SSD") {
		t.Fatal("this Mac's own disk is on the screen")
	}
	a.press("esc")
	a.wants("Which Mac will run macOS 27?")
	a.toPlan()
	a.wants("44 GB", "2 files, each checked", "72 GB", "of 812 GB free", "25 min", "Drive  disk4",
		"Reduced security", "holds nothing you need", "protect.", "Erase disk4 and make the installer")
	a.press("esc")
	a.wants("Which USB drive?")
	a.until("read", func() bool { return !a.m.make.scanning })
	a.press("enter")
	a.until("checked", func() bool { return !a.m.make.checking })
	a.press("r")
	a.wants("Checking this Mac and the drive")
	a.until("checked", func() bool { return !a.m.make.checking })

	a.press("enter")
	a.wants("Erase disk4?")
	a.press("esc")
	if a.m.dialog.Top() != nil || a.m.make.stage != stagePlan {
		t.Fatal("esc leaves the question and stays at the plan")
	}
	a.press("enter", "disk", "enter")
	a.wants("That is not the drive's name")
	if a.m.run != nil {
		t.Fatal("a wrong name started the job")
	}
	a.press("4", "enter")
	a.until("made", func() bool { return a.m.run != nil && a.m.run.done })
	a.wants("Installer", "ready", "Hold the Option key", "✓ Done")
	if o := a.m.Outcome(); !o.Ran || o.Err != nil || o.Stopped {
		t.Fatalf("%+v", o)
	}
	a.press("enter")
	a.wants("Which USB drive?")
	a.press("q")
	a.until("the app closes", func() bool { return a.quit })
}

func TestAnotherMacIsTypedAndDamagedTextIsRefused(t *testing.T) {
	a := start(t, newFake())
	a.press("down", "enter", "my mac", "enter")
	a.wants("Model Identifier", "Type it as System Report shows it")
	a.m.dialog.Remove("model")
	a.press("enter", "MacBookAir5,2", "enter")
	a.until("read", func() bool { return !a.m.make.scanning })
	if a.m.make.c.Mac.Model != "MacBookAir5,2" || a.m.make.stage != stageDrive {
		t.Fatalf("%+v at %d", a.m.make.c.Mac, a.m.make.stage)
	}
	for id, want := range map[string]bool{"MacBookPro9,2": true, "iMac14,1": true, "MacBookPro": false, "9,2": false, "../x1,1": false, "Mac,1": false, "": false} {
		if modelID(id) != want {
			t.Errorf("%q: %v", id, !want)
		}
	}
}

func TestAProblemStopsThePlanAndAWarningDoesNot(t *testing.T) {
	f := newFake()
	f.checks = []engine.Check{{Name: "macOS", State: engine.OK, Detail: "macOS 27.2"}, {Name: "disk", State: engine.Fail, Detail: "12 GB free", Fix: "free about 60 GB"}}
	a := start(t, f)
	a.toPlan()
	a.wants("Disk: 12 GB free.", "Free about 60 GB.", "Not ready")
	if a.shows("macOS 27.2\n") || a.shows("MacOS: ") {
		t.Error("a check that is fine is on the screen")
	}
	a.press("enter")
	if a.m.dialog.Top() != nil {
		t.Fatal("the erase question opened although a check failed")
	}
	f.checks[1].State = engine.Warn
	a.press("r")
	a.until("checked", func() bool { return !a.m.make.checking })
	a.press("enter")
	a.wants("Erase disk4?")
}

func TestWithoutTheSecurityStatementNothingGoesOn(t *testing.T) {
	f := newFake()
	f.data.Statement = ""
	a := start(t, f)
	a.toPlan()
	a.press("enter")
	a.wants("The security statement is missing")
	if a.m.dialog.Top() != nil {
		t.Fatal("the erase question opened")
	}
}

func TestADriveSwappedBeforeTheNameIsTypedIsRefused(t *testing.T) {
	f := newFake()
	a := start(t, f)
	a.toPlan()
	a.press("enter")
	f.swapped = true
	a.press("disk4", "enter")
	a.until("refused", func() bool { return a.shows("may not be erased") })
	a.wants("partitions changed", "Nothing was erased")
	a.press("esc")
	a.wants("Which USB drive?")
	if a.m.run != nil {
		t.Fatal("a job began")
	}
}

func TestADriveSwappedAfterTheConfirmationIsRefused(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.toMake() // it waits in the first download
	f.swapped = true
	close(f.gate)
	a.until("refused", func() bool { return a.m.run.done })
	a.wants("The drive disk4 may not be erased", "Now: nothing was erased.", "✗ Make")
	if s := a.m.run.board.Step(work.StepErase).State; s != work.Failed {
		t.Errorf("the erase step: %s", s)
	}
	if s := a.m.run.board.Step(work.StepWrite).State; s != work.Waiting {
		t.Errorf("the writing step: %s", s)
	}
}

func TestWrongThenRightPassword(t *testing.T) {
	f := newFake()
	f.password = true
	a := start(t, f)
	a.toMake()
	asks := func() bool {
		d, ok := a.m.dialog.Top().(*dialog.Password)
		return ok && !d.Checking()
	}
	a.until("asked", asks)
	a.press("enter")
	a.wants("Type your password first")
	a.press("hunter2")
	a.wants("*******")
	a.press("enter")
	a.wants("Checking the password")
	if a.shows("***") {
		t.Error("the field was not emptied")
	}
	a.until("asked again", asks)
	a.wants("That password was not accepted. Try again.")
	a.send(tea.PasteMsg{Content: secret}) // a password manager pastes it
	a.press("enter")
	a.until("made", func() bool { return a.m.run.done })
	if a.m.run.err != nil || f.asked != 2 || a.m.dialog.Top() != nil {
		t.Fatalf("%v, asked %d times, open %v", a.m.run.err, f.asked, a.m.dialog.Top())
	}
	a.press("l")
	if s := a.seen.String(); strings.Contains(s, secret) || strings.Contains(s, "hunter2") {
		t.Fatal("a password was on the screen")
	}
	if s := fmt.Sprintf("%+v", a.m.run.log); strings.Contains(s, secret) || strings.Contains(s, "hunter2") {
		t.Fatal("a password is in the log")
	}
}

func TestClosingThePasswordStopsTheJobInWords(t *testing.T) {
	f := newFake()
	f.password = true
	a := start(t, f)
	a.toMake()
	a.until("asked", func() bool { return a.m.dialog.Get(dialog.PasswordID) != nil })
	a.press("esc")
	a.until("ended", func() bool { return a.m.run.done })
	a.wants("The administrator password was not given", "Now: nothing was erased.")
	a.press("enter") // try again
	a.until("checked", func() bool { return !a.m.make.checking })
	a.wants("Erase disk4 and make the installer")
}

func TestAFailureInAMiddleLayer(t *testing.T) {
	f := newFake()
	f.fail = work.MakeStep("oclp_hardware")
	a := start(t, f)
	a.toMake()
	a.until("failed", func() bool { return a.m.run.done })
	for _, size := range [][2]int{{80, 24}, {156, 41}} {
		a.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		a.wants("✗ Graphics, Wi-Fi, audio could not be made", "A file in it is damaged.", "Now: the USB drive is erased and holds no installer.",
			"1. Try again: what is done is kept", "2. Make a report if it fails again")
	}
	a.wants("✗ Graphics, Wi-Fi, audio", "failed", "✓ disk4") // the layer in the stack, and the drive under it
	if o := a.m.Outcome(); o.Err == nil || o.Stopped {
		t.Errorf("%+v", o)
	}
}

// everywhere opens every screen and dialog a person can be at while the installer is made.
var everywhere = map[string]func(a *app){
	"make":           func(*app) {},
	"log":            func(a *app) { a.press("l") },
	"images":         func(a *app) { a.press("2") },
	"netboot":        func(a *app) { a.press("3") },
	"find":           func(a *app) { a.press("ctrl+k") },
	"help":           func(a *app) { a.press("?") },
	"release":        func(a *app) { a.press("ctrl+k", "this release", "enter", "enter") },
	"licences":       func(a *app) { a.press("5", "down", "down", "down", "down", "enter") },
	"theme":          func(a *app) { a.press("4", "down", "down", "enter") },
	"configure":      func(a *app) { a.press("4") },
	"update":         func(a *app) { a.press("5") },
	"leave question": func(a *app) { a.press("q") },
	"build name": func(a *app) {
		a.press("2")
		a.until("read", func() bool { return !a.m.images.loading })
		a.press("n", "enter")
	},
	"delete name": func(a *app) {
		a.press("2")
		a.until("read", func() bool { return !a.m.images.loading })
		a.press("d")
	},
	"too small": func(a *app) { a.send(tea.WindowSizeMsg{Width: 30, Height: 8}) },
}

func TestQuittingFromEverywhereStopsTheJobAndWaits(t *testing.T) {
	ways := map[string]func(a *app){
		"ctrl+c twice": func(a *app) {
			if a.m.dialog.Get("leave") != nil { // the question is there already: ctrl+c answers it
				a.press("ctrl+c")
				return
			}
			if a.press("ctrl+c"); a.m.dialog.Get("leave") == nil || a.m.leaving {
				a.t.Fatal("ctrl+c did not ask")
			}
			a.press("ctrl+c")
		},
		"ctrl+c and stop and quit": func(a *app) {
			open := a.m.dialog.Get("leave") != nil
			if a.press("ctrl+c"); open {
				return // it was the answer
			}
			a.send(tea.WindowSizeMsg{Width: 80, Height: 24})
			a.wants("Nothing is erased yet", "Stop the job", "Stop and quit")
			a.press("right", "enter")
		},
		"closed window": func(a *app) { a.send(HangupMsg{}) },
	}
	for at, open := range everywhere {
		for way, leave := range ways {
			t.Run(at+"/"+way, func(t *testing.T) {
				f := newFake()
				f.gate = make(chan struct{}) // it never finishes by itself
				a := start(t, f)
				a.toMake()
				open(a)
				leave(a)
				if a.quit {
					t.Fatal("it closed before the job had stopped")
				}
				a.until("the app closes", func() bool { return a.quit })
				if !f.cleaned || !a.m.run.done || !a.m.Outcome().Stopped || a.m.Job() != nil {
					t.Fatalf("cleaned %v, outcome %+v", f.cleaned, a.m.Outcome())
				}
			})
		}
	}
}

func TestQuittingWhileTheJobAsks(t *testing.T) {
	for _, way := range []tea.Msg{tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}, HangupMsg{}} {
		f := newFake()
		f.password = true
		a := start(t, f)
		a.toMake()
		a.until("asked", func() bool { return a.m.dialog.Get(dialog.PasswordID) != nil })
		a.press("q") // a letter of the password
		if a.m.dialog.Get("leave") != nil {
			t.Fatal("q in the password field asked to quit")
		}
		a.send(way)
		if a.m.dialog.Get("leave") != nil {
			a.press("right", "enter")
		}
		a.until("the app closes", func() bool { return a.quit })
		if !f.cleaned {
			t.Error("the job was left behind")
		}
	}
}

func TestQAsksOnEveryPageAndNoKeepsTheJob(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.toMake()
	for i := range pageNames {
		a.press(fmt.Sprint(i + 1))
		a.press("q")
		a.wants("is not finished", "Stop the job", "Stop and quit")
		a.press("n", "y", "x", "p") // no letter answers it: only the arrows, enter and esc
		if a.m.dialog.Get("leave") == nil {
			t.Fatal("a letter closed the question")
		}
		a.press("esc")
		if a.m.dialog.Top() != nil || !a.m.run.running() {
			t.Fatal("esc did not keep the job")
		}
	}
	close(f.gate)
	a.until("made", func() bool { return a.m.run.done })
	if a.m.run.err != nil || a.quit {
		t.Fatal(a.m.run.err)
	}
}

func TestStopStaysInTheApp(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.toMake()
	a.press("q", "enter") // the cursor starts on "Stop the job"
	a.wants("Stopping. hao cleans up first")
	a.until("stopped", func() bool { return a.m.run.done })
	a.wants("! Stopped", "Nothing is erased yet")
	if a.quit || a.m.dialog.Top() != nil {
		t.Fatal("it closed")
	}
}

func TestWhatStoppingLeavesChangesWithTheErase(t *testing.T) {
	a := start(t, newFake())
	p := a.f.Make(Choices{}, work.Target{})
	a.m.Show(p, []work.Event{work.Began{Plan: p.Plan, At: noon}})
	a.press("q")
	a.wants("Nothing is erased yet")
	a.send(eventsMsg{a.m.run.id, []work.Event{work.Start{Step: work.StepErase, At: noon}}})
	a.wants("The USB drive is erased already")
}

func TestOneJobAtATime(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.toMake()
	first := a.m.run
	a.press("2")
	a.until("read", func() bool { return !a.m.images.loading })
	a.press("right", "down", "enter") // the image's actions, then Verify
	a.wants("Making the installer is still running")
	a.press("ctrl+k", "verify the", "enter", "enter")
	if a.m.run != first || !first.running() {
		t.Fatal("a second job took the first one's place")
	}
}

func TestImages(t *testing.T) {
	a := start(t, newFake(), func(o *Options) { o.For = "MacBookPro9,2" })
	a.press("2")
	a.until("read", func() bool { return !a.m.images.loading })
	a.wants("one", "39.2 GB", "not connected", newImage)
	a.press("d", "on", "enter")
	a.wants("That is not its name")
	a.press("e", "enter")
	a.until("deleted", func() bool { return a.m.run != nil && a.m.run.done })
	a.press("enter", "down", "down", "enter") // the last row builds one: first for which Mac
	a.wants("Which Mac is the image for?")
	a.press("enter")
	a.wants("standard-2")
	a.press(" x", "enter")
	a.wants("Letters, digits")
	a.press("backspace", "backspace", "enter")
	a.until("built", func() bool { return a.m.run != nil && a.m.run.done })
	if got := a.m.run.task.Plan.Title; got != "Building standard-2" || a.f.builtFor != "MacBookPro9,2" {
		t.Error(got, a.f.builtFor)
	}
	a.press("enter")
	a.until("read", func() bool { return !a.m.images.loading })
	a.press("up", "enter")
	a.wants("Put on an installer", "Verify", "Delete")
	a.press("enter")
	a.wants("gone is not there")
	a.press("esc", "up", "right", "enter")
	if a.m.page != pageMake || a.m.make.c.Image == nil || a.m.make.c.Image.Name != "one" {
		t.Fatal("the image is not on its way to an installer")
	}
	a.toPlan()
	a.wants("Image", "one")
}

func TestNetBootAsksForTheDigits(t *testing.T) {
	for _, yes := range []string{"y", "n"} {
		a := start(t, newFake())
		a.press("3")
		a.until("read", func() bool { return !a.m.netboot.loading })
		a.press("enter")
		a.until("asked", func() bool { return a.m.yesno != nil })
		a.wants("Does the MacBook Pro show 472 913?")
		a.press(yes)
		a.until("ended", func() bool { return a.m.run.done })
		if (yes == "y") != (a.m.run.err == nil) {
			t.Errorf("%s: %v", yes, a.m.run.err)
		}
	}
	f := newFake()
	f.noCable = true
	a := start(t, f)
	a.press("3")
	a.until("read", func() bool { return !a.m.netboot.loading })
	a.press("enter")
	a.wants("none found")
	if a.m.run != nil {
		t.Error("it serves without a cable")
	}
}

// ctrl+k finds a row of a pane, and goes there; what the row does is enter's, there. Configure keeps what it sets.
func TestFindAndConfigure(t *testing.T) {
	a := start(t, newFake())
	was := a.m.look.theme.ID
	a.press("ctrl+k", "zzz")
	a.wants("Nothing is called that")
	a.press("esc", "ctrl+k", "theme", "enter")
	if a.m.page != pageConfigure || a.m.configure.rows.id() != "theme" || a.m.dialog.Top() != nil {
		t.Fatalf("find went to %d, row %s", a.m.page, a.m.configure.rows.id())
	}
	a.press("enter", "down")
	if a.m.look.theme.ID == was {
		t.Fatal("no preview")
	}
	a.press("esc")
	if a.m.look.theme.ID != was || len(a.f.saved) != 0 {
		t.Fatal("esc kept the theme")
	}
	a.press("enter", "down", "enter")
	a.until("kept", func() bool { return len(a.f.saved) == 1 })
	if p := <-a.f.saved; p.Theme == was {
		t.Error("the old theme was kept")
	}
	a.press("down", "enter") // motion
	a.until("kept", func() bool { return len(a.f.saved) == 1 })
	if p := <-a.f.saved; p.Motion == nil || !*p.Motion {
		t.Error("motion is not on")
	}
	a.press("up", "up", "up", "enter") // the Mac
	a.wants("The Mac hao is set up for")
	a.press("enter")
	a.until("kept", func() bool { return len(a.f.saved) == 1 })
	if p := <-a.f.saved; p.Mac != "MacBookPro9,2" {
		t.Errorf("the Mac kept is %q", p.Mac)
	}
	a.wants("The image for MacBookPro9,2", "41.4 GB")
	a.press("down")
	a.until("the places are read", func() bool { return !a.m.configure.loading })
	a.wants("~/Library/Caches/hao", "44.0 GB", "812.0 GB free")
}

// The Update pane says whether there is a newer release in each of its states, and runs the release's jobs.
func TestUpdatePane(t *testing.T) {
	f := newFake()
	f.asked2 = make(chan struct{})
	a := start(t, f)
	a.press("5", "down")
	a.wants("Asking whether there is one", "asking")
	f.newer = &Newer{Version: "v0.0.2", Size: 12e6}
	close(f.asked2)
	a.until("answered", func() bool { return !a.m.updates.asking })
	a.wants("v0.0.2", engine.HumanSize(12e6), "enter update")
	a.press("enter")
	a.until("updated", func() bool { return a.m.run != nil && a.m.run.done })
	if a.m.run.task.Plan.Title != "Updating to v0.0.2" {
		t.Error(a.m.run.task.Plan.Title)
	}
	a.press("enter")
	f.newer, f.asked2 = nil, nil
	a.run(a.m.updates.ask(a.m))
	a.until("answered", func() bool { return !a.m.updates.asking })
	a.wants("Could not ask", "The server did not answer", "enter ask again")
	f.newer = &Newer{}
	a.press("enter")
	a.until("answered", func() bool { return !a.m.updates.asking })
	a.wants("v0.0.1 is the newest")
	a.press("up")
	a.wants("Release", "signed", "not checked yet")
	a.press("down", "down", "enter")
	a.until("verified", func() bool { return a.m.run != nil && a.m.run.done })
	a.press("enter", "up", "up")
	a.wants("every file is right")
	a.press("down", "down", "down", "enter")
	a.until("made", func() bool { return a.m.run != nil && a.m.run.done })
	a.press("enter")
	if a.m.run != nil {
		t.Error("the report stays on the screen")
	}
	a.press("down", "enter")
	a.wants("Licences", "A licence.")
}

// Every key the footer and the key list show does something where they show it.
func TestShownKeysWork(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.toMake()
	a.press("l")
	a.wants("scroll", "esc close")
	a.press("esc")
	a.wants("space pause")
	a.press("up", "up", "up")
	a.wants("space pause all")
	a.press("?")
	a.wants("the log", "open a page", "stop and quit")
}

func TestResizeInTheMiddle(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f, func(o *Options) { o.NoColor = false })
	a.toMake()
	sizes := [][2]int{{80, 24}, {99, 24}, {100, 24}, {120, 36}, {123, 70}, {144, 38}, {156, 41}, {214, 47}, {378, 70}, {40, 12}, {20, 6}, {1, 1}, {80, 24}}
	for _, s := range sizes { // send checks every cell
		a.send(tea.WindowSizeMsg{Width: s[0], Height: s[1]})
		if fits := s[0] >= minW && s[1] >= minH; fits != a.shows("Making the installer") {
			t.Errorf("%v:\n%s", s, a.screen())
		}
	}
	a.press("ctrl+k")
	for _, s := range sizes {
		a.send(tea.WindowSizeMsg{Width: s[0], Height: s[1]})
	}
	if !a.m.run.running() {
		t.Fatal("the job did not go on")
	}
}

func TestEveryThemeAndScreenFillsTheWindow(t *testing.T) {
	a := start(t, newFake(), func(o *Options) { o.NoColor = false })
	for range 18 {
		a.press("4")
		a.m.configure.rows.to("theme")
		a.press("enter", "down", "enter")
		a.press("1", "2", "3", "4", "5")
	}
}

func TestAnIdleAppSchedulesNoTicks(t *testing.T) {
	a := start(t, newFake(), func(o *Options) { o.Motion, o.Splash = true, true })
	idle := func(where string) {
		t.Helper()
		a.until("idle: "+where, func() bool { return a.open == 0 }) // nothing is scheduled any more
		if a.m.frames || a.m.spins {
			t.Errorf("%s: a clock is marked as running", where)
		}
	}
	idle("the first question")
	if a.ticks < 10 || a.m.splash != nil {
		t.Errorf("the splash took %d ticks", a.ticks)
	}
	for i := range pageNames {
		a.press(fmt.Sprint(i + 1))
		idle(pageNames[a.m.page])
	}
	a.press("1")
	a.press("ctrl+k")
	idle("the command list, with a cursor in it")
	a.press("esc")
	a.toPlan()
	a.press("enter")
	idle("the erase question")
	a.press("disk4", "enter")
	a.until("made", func() bool { return a.m.run != nil && a.m.run.done })
	idle("done")
}

func TestAnyKeySkipsTheSplash(t *testing.T) {
	a := start(t, newFake(), func(o *Options) { o.Motion, o.Splash = true, true })
	a.m.splash = newSplash()
	a.press("enter")
	a.wants("Which Mac will run macOS 27?")
	still := start(t, newFake(), func(o *Options) { o.Splash = true })
	if still.m.splash != nil {
		t.Error("there is a splash without motion")
	}
}

func TestReducedMotionKeepsTheValues(t *testing.T) {
	a := start(t, newFake())
	task := a.f.Make(Choices{}, work.Target{})
	id := work.GetStep("Restore.ipsw")
	a.m.Show(task, []work.Event{work.Began{Plan: task.Plan, At: noon}, work.Start{Step: id, At: noon}})
	a.send(eventsMsg{a.m.run.id, []work.Event{work.Progress{Step: id, Done: 1, Total: 2, Fraction: 0.5, At: noon}}})
	if a.m.run.stack.moving() || a.m.run.stack.fill[work.LayerApps][0].pos == 0 {
		t.Error("the fill is interpolated, or not there")
	}
}

func TestTenThousandProgressEvents(t *testing.T) {
	a := start(t, newFake(), func(o *Options) { o.Motion = true })
	task := a.f.Make(Choices{}, work.Target{})
	id := work.GetStep("Restore.ipsw")
	a.m.Show(task, []work.Event{work.Began{Plan: task.Plan, At: noon}, work.Start{Step: id, At: noon}})
	began := time.Now()
	for i := range int64(10_000) {
		_, cmd := a.m.Update(eventsMsg{a.m.run.id, []work.Event{work.Progress{Step: id, Phase: "downloading", Item: "Restore.ipsw", Done: i + 1, Total: 10_000,
			Fraction: float64(i+1) / 10_000, At: noon.Add(time.Duration(i) * time.Millisecond)}}})
		a.run(cmd)
	}
	if a.open > 10 {
		t.Errorf("%d commands wait: the clocks are scheduled once, not once per event", a.open)
	}
	if v := a.m.run.board.Step(id); v.Done != 10_000 || v.Fraction != 1 {
		t.Errorf("the last value is lost: %+v", v)
	}
	a.until("settled", func() bool { return !a.m.run.stack.moving() })
	t.Logf("10,000 events in %s", time.Since(began))
}

func TestLogFollowsAndIsBounded(t *testing.T) {
	var g logView
	for i := range maxLog + 50 {
		g.add(noon, work.Info, fmt.Sprintf("line %d", i))
	}
	l := &look{}
	last := func() string { return strings.Join(g.view(l, "Job", 60, 12), "\n") }
	if len(g.lines) != maxLog || !strings.Contains(last(), fmt.Sprintf("line %d", maxLog+49)) {
		t.Fatal(last())
	}
	g.key("up", 10)
	before := fmt.Sprintf("line %d", maxLog+48)
	g.add(noon, work.Info, "newer")
	if s := last(); !strings.Contains(s, before) || strings.Contains(s, "newer\n") || !strings.Contains(s, "2 newer lines below") {
		t.Fatalf("what was read moved away:\n%s", s)
	}
	g.key("end", 10)
	if !strings.Contains(last(), "newer") {
		t.Fatal("end does not follow again")
	}
}

func TestPlainOutput(t *testing.T) {
	f := newFake()
	var w strings.Builder
	o := Plain(t.Context(), &w, f.small("Job"))
	lines := strings.Split(strings.TrimSpace(w.String()), "\n")
	if o.Err != nil || len(lines) < 2 || !strings.HasSuffix(lines[0], " one, 0 s") || lines[1] != "The USB installer is ready." {
		t.Errorf("%v\n%s", o.Err, w.String())
	}
	if strings.Contains(w.String(), "\x1b") {
		t.Error("escape codes in a pipe")
	}
	f.password = true
	w.Reset()
	o = Plain(t.Context(), &w, f.small("Job"))
	var st *work.Stop
	if !errors.As(o.Err, &st) || !strings.Contains(w.String(), "cannot ask for it in a pipe") || !strings.Contains(w.String(), "Now: nothing was erased.") {
		t.Errorf("%v\n%s", o.Err, w.String())
	}
	w.Reset()
	if Doctor(&w, []engine.Check{{Name: "disk", State: engine.Fail, Detail: "full", Fix: "make room"}}) || !strings.Contains(w.String(), "fail  disk") {
		t.Error(w.String())
	}
}

func TestWords(t *testing.T) {
	for in, want := range map[string]string{"the download": "The download", "v0.0.1": "v0.0.1", "fd83bda09": "fd83bda09", "macOS 27": "macOS 27", "hao": "hao", "": "", "/Volumes/x": "/Volumes/x"} {
		if got := sentence(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	for d, want := range map[time.Duration]string{0: "0 s", 45 * time.Second: "45 s", 577 * time.Second: "9 min 37 s", 50 * time.Minute: "50 min", 65 * time.Minute: "1 h 5 min"} {
		if got := span(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
	for _, c := range []struct {
		done, total int64
		want        string
	}{{9_500_000_000, 25_600_000_000, "9.5 of 25.6 GB"}, {500_000_000, 25_600_000_000, "0.5 of 25.6 GB"}, {3_000_000, 800_000_000, "3 of 800 MB"}, {10, 5_000_000, "10 bytes of 5 MB"}} {
		if got := amount(c.done, c.total); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// find is the place of TEXT on the screen.
func (a *app) find(text string) (x, y int) {
	a.t.Helper()
	for y, row := range strings.Split(a.screen(), "\n") {
		if at := strings.Index(row, text); at >= 0 {
			return ansi.StringWidth(row[:at]), y
		}
	}
	a.t.Fatalf("%q is not on the screen:\n%s", text, a.screen())
	return 0, 0
}

func (a *app) click(text string) {
	a.t.Helper()
	x, y := a.find(text)
	a.send(tea.MouseClickMsg{X: x + 1, Y: y, Button: tea.MouseLeft})
}

// clickLast clicks the last place of TEXT on the screen: a row of a list under tiles that name the same thing.
func (a *app) clickLast(text string) {
	a.t.Helper()
	rows := strings.Split(a.screen(), "\n")
	for y := len(rows) - 1; y >= 0; y-- {
		if at := strings.LastIndex(rows[y], text); at >= 0 {
			a.send(tea.MouseClickMsg{X: ansi.StringWidth(rows[y][:at]) + 1, Y: y, Button: tea.MouseLeft})
			return
		}
	}
	a.t.Fatalf("%q is not on the screen", text)
}

func TestTheMouseDoesWhatTheKeysDo(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {156, 41}, {214, 47}} {
		a := start(t, newFake())
		a.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		a.until("drives", func() bool { return !a.m.make.scanning })
		a.click("Images")
		if a.m.page != pageImages {
			t.Fatalf("%v: a click on the menu opened page %d", size, a.m.page)
		}
		a.click("Make installer")
		a.click("Another Intel Mac") // moves there
		if a.m.make.mac != len(a.m.make.macs)-1 || a.m.dialog.Top() != nil {
			t.Fatalf("%v: a click on an answer chose %d", size, a.m.make.mac)
		}
		a.click("MacBook Pro (13-inch")
		a.click("MacBook Pro (13-inch") // and a second click goes on
		a.until("drives", func() bool { return a.m.make.stage == stageDrive && !a.m.make.scanning })
		a.click("choose") // the hint of a key is the key
		a.until("the plan", func() bool { return a.m.make.brief != nil })
		a.click("and make the installer")
		a.wants("Erase disk4?")
		a.click("go back")
		if a.m.dialog.Top() != nil {
			t.Fatalf("%v: the dialog's hint did nothing", size)
		}
	}
}

func TestAFailureCanBeCopied(t *testing.T) {
	f := newFake()
	f.fail = work.MakeStep("oclp_hardware")
	a := start(t, f)
	a.toMake()
	a.until("failed", func() bool { return a.m.run.done })
	text := a.m.run.text()
	if !strings.Contains(text, "a file in it is damaged") && !strings.Contains(text, "A file in it is damaged") || strings.Contains(text, "\x1b") {
		t.Error(text)
	}
	a.press("c")
	a.wants("Copied what went wrong")
}

func TestEachThingIsInTheLogOnce(t *testing.T) {
	a := start(t, newFake())
	a.toMake()
	a.until("done", func() bool { return a.m.run.done })
	seen := map[string]int{}
	for _, x := range a.m.run.log.lines {
		name, _, _ := strings.Cut(x.text, ", ")
		seen[name]++
	}
	for _, s := range a.m.run.board.Steps("") {
		name, _, _ := strings.Cut(cmp.Or(s.File, s.Name), ", ")
		if seen[name] != 1 {
			t.Errorf("%s is in the log %d times", name, seen[name])
		}
	}
}

// The download manager: each file can be held, goes on, and is tried again, and the others do not wait for it.
func TestDownloadsArePausedResumedAndTriedAgain(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.toMake()
	system, tahoe := work.GetStep("Restore.ipsw"), work.GetStep("InstallAssistant.pkg")
	state := func(id work.StepID) work.State { return a.m.run.board.Step(id).State }
	a.until("both arrive", func() bool { return state(system) == work.Running && state(tahoe) == work.Running })
	a.press("down", "space")
	a.until("held", func() bool { return state(tahoe) == work.Paused })
	a.wants("paused", "space resume")
	if state(system) != work.Running {
		t.Fatal("the other one does not go on")
	}
	a.press("up", "up", "space") // on the heading: all of them
	a.until("all held", func() bool { return state(system) == work.Paused })
	a.wants("space resume all")
	if !a.m.run.board.Idle() || a.m.waiting() {
		t.Error("something still turns although everything is paused")
	}
	a.press("space")
	a.until("all go on", func() bool { return state(system) == work.Running && state(tahoe) == work.Running })
	f.fail = tahoe
	close(f.gate)
	a.until("one failed and the other is there", func() bool { return state(tahoe) == work.Failed && state(system) == work.Done })
	if a.m.run.done {
		t.Fatal("a failed download ended the job")
	}
	a.press("down")
	a.wants("failed", "A file in it is damaged", "space try again", "waiting for you")
	a.press("space")
	a.until("made", func() bool { return a.m.run.done })
	if a.m.run.err != nil {
		t.Fatal(a.m.run.err)
	}
}

// tab goes round the panes: the downloads, the stack, the menu. In the menu the arrows open the pages.
func TestNavigationIsTheSameEverywhere(t *testing.T) {
	f := newFake()
	f.gate = make(chan struct{})
	a := start(t, f)
	a.press("tab")
	if !a.m.inMenu {
		t.Fatal("tab does not go to the menu")
	}
	a.press("down")
	if a.m.page != pageImages {
		t.Fatal("an arrow in the menu does not open the next page")
	}
	a.press("up", "enter", "down")
	if a.m.inMenu || a.m.page != pageMake || a.m.make.mac != 1 {
		t.Fatalf("enter does not go to the page: menu %v, page %d, answer %d", a.m.inMenu, a.m.page, a.m.make.mac)
	}
	a.press("up")
	a.toMake()
	where := func() string {
		switch r := a.m.run; {
		case a.m.inMenu:
			return "menu"
		case r.inStack(files(&r.board)):
			return "stack"
		}
		return "downloads"
	}
	for _, want := range []string{"downloads", "stack", "menu", "downloads"} {
		if got := where(); got != want {
			t.Fatalf("at %s, want %s", got, want)
		}
		a.press("tab")
	}
	a.press("shift+tab", "shift+tab")
	if got := where(); got != "menu" {
		t.Fatalf("shift+tab goes to %s", got)
	}
	a.press("enter", "right")
	if got := where(); got != "stack" {
		t.Fatalf("the right arrow goes to %s", got)
	}
	a.press("left")
	if got := where(); got != "downloads" {
		t.Fatalf("the left arrow goes to %s", got)
	}
}

// Whatever is chosen, the screen says what it is.
func TestEverythingInTheJobIsExplained(t *testing.T) {
	a := start(t, newFake())
	a.send(tea.WindowSizeMsg{Width: 214, Height: 47})
	task := a.f.Make(Choices{}, work.Target{})
	a.m.Show(task, moments(task.Plan)["37"])
	for _, s := range a.m.run.board.Steps("") {
		if s.ID.IsDownload() && s.About == "" {
			t.Errorf("%s is not explained", s.Name)
		}
	}
	for i, k := range a.m.run.bricks() {
		a.m.run.toLayer(i)
		words, _ := a.m.run.image().words(k.ID)
		if words.About == "" || !a.shows(words.About[:20]) {
			t.Errorf("%s is not explained:\n%s", k.Name, a.screen())
		}
	}
}

// In Configure and Update a click chooses a row and a second click is enter, at every size; the last row's ? is a key too.
func TestClicksInThePanes(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {144, 40}, {214, 47}} {
		a := start(t, newFake())
		a.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		a.press("4")
		a.clickLast("Theme")
		if a.m.configure.rows.id() != "theme" {
			t.Fatalf("%v: a click chose %s", size, a.m.configure.rows.id())
		}
		a.clickLast("Theme")
		if a.m.dialog.Get("theme") == nil {
			t.Fatalf("%v: a second click did not open the themes", size)
		}
		a.press("esc", "5")
		a.click("Licences")
		a.click("Licences")
		if a.m.dialog.Get("licences") == nil {
			t.Fatalf("%v: no licences", size)
		}
		a.press("esc")
		a.click("? keys")
		if a.m.dialog.Get(dialog.HelpID) == nil {
			t.Fatalf("%v: ? in the last row is not a key", size)
		}
	}
}

// The security statement becomes rows and keeps every fact it has; one that says something else is shown as it is written.
func TestSecurityStatementAsRows(t *testing.T) {
	l := &start(t, newFake()).m.look
	whole := engine.LoadData("../../../..").Statement
	got := strings.Join(strings.Fields(ansi.Strip(strings.Join(security(l, whole, 70), "\n"))), " ")
	for _, fact := range []string{"Reduced security", "developer preview", "not as secure as macOS on a supported Mac", "System Integrity Protection",
		"partly off", "Code-signature enforcement (AMFI)", "relaxed", "Sealed system volume", "Secure Boot", "holds nothing you need to protect"} {
		if !strings.Contains(got, fact) {
			t.Errorf("%q is gone:\n%s", fact, got)
		}
	}
	if got := ansi.Strip(strings.Join(security(l, statement, 70), "\n")); !strings.Contains(got, "Secure Boot is off") {
		t.Errorf("another statement is not whole:\n%s", got)
	}
}

// The stack reads three ways on Plan: by size, by order, and how hao install lays the image down, one step at a time.
func TestTheStackReadsThreeWays(t *testing.T) {
	a := start(t, newFake())
	a.send(tea.WindowSizeMsg{Width: 156, Height: 41})
	a.toPlan()
	a.wants("41.4 GB", "to scale", "Programs, apps and data", "v by order")
	a.press("v")
	a.wants("files", "v build it")
	a.press("v")
	a.wants("How hao install lays it down on the MacBook Pro", "Layer 1 of 10", "An empty disk")
	a.press("right")
	a.wants("Layer 2 of 10", "Golden Gate's System")
	for range 10 {
		a.press("right")
	}
	a.wants("Sealed", "sealed")
	a.press("v")
	a.wants("to scale")
	a.press("esc") // another step: its own view again
	a.until("read", func() bool { return !a.m.make.scanning })
	a.wants("to scale")
}

// The runtime's parts are chosen with the right arrow, and the chosen way of running code is shown as its strip.
func TestTheRuntimesPartsAndItsStrip(t *testing.T) {
	a := start(t, newFake())
	a.send(tea.WindowSizeMsg{Width: 214, Height: 47})
	task := a.f.Make(Choices{}, work.Target{})
	a.m.Show(task, moments(task.Plan)["37"])
	a.press("right") // to the stack
	ks := a.m.run.bricks()
	a.m.run.toLayer(slices.IndexFunc(ks, func(k brick) bool { return k.ID == work.LayerRuntime }))
	a.press("right") // its parts
	words, _ := a.m.run.image().words(work.LayerRuntime)
	a.wants("hao-runtime", "Translated ahead", "ARM64", "x86_64", words.Parts[0].Note)
	a.press("down")
	if a.m.run.stack.way != "jit" {
		t.Errorf("the strip shows %q", a.m.run.stack.way)
	}
	a.press("left")
	if a.m.run.part != -1 || a.shows("ARM64") {
		t.Error("left does not leave the parts")
	}
}

// In Images a click chooses an image or one of its actions under the list, and a second click is enter; in NetBoot a click
// chooses what is installed. At every size the actions are on the screen.
func TestClicksInImagesAndNetBoot(t *testing.T) {
	for _, size := range [][2]int{{100, 30}, {144, 41}, {214, 47}} {
		a := start(t, newFake())
		a.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		a.press("2")
		a.until("read", func() bool { return !a.m.images.loading })
		a.clickLast("Verify")
		if !a.m.images.right || a.m.images.acts.id() != "verify" {
			t.Fatalf("%v: a click chose %q", size, a.m.images.acts.id())
		}
		a.clickLast("Delete")
		a.clickLast("Delete")
		if a.m.dialog.Get("delete") == nil {
			t.Fatalf("%v: a second click on Delete asked nothing", size)
		}
		a.press("esc")
		a.click(newImage)
		if a.m.images.right || a.m.images.current() != nil {
			t.Fatalf("%v: a click did not choose the row for a new image", size)
		}
		a.press("3")
		a.until("read", func() bool { return !a.m.netboot.loading })
		a.clickLast("one")
		if a.m.netboot.offer(a.m) == nil {
			t.Fatalf("%v: a click did not choose the image", size)
		}
	}
}

// A path is broken after a slash and nothing of it is left out.
func TestAPathWrapsAtASlash(t *testing.T) {
	path := "/Volumes/A drive/hao-images/standard-MacBookPro9.2-26B131-with-a-very-long-name"
	lines := pathLines(path, 24)
	if strings.Join(lines, "") != path {
		t.Fatalf("something is cut: %q", lines)
	}
	for i, l := range lines {
		if ansi.StringWidth(l) > 24 {
			t.Errorf("line %d is %d cells: %q", i, ansi.StringWidth(l), l)
		}
	}
	if lines[0] != "/Volumes/A drive/" {
		t.Errorf("the first break is not after a slash: %q", lines)
	}
}
