package app

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/ui"
)

// newTest builds the app over the trimmed test release, a pretend Mac and no motion; prefs go to a temp file.
func newTest(t *testing.T, start int, themeID string) *Model {
	t.Helper()
	r, err := engine.LoadRelease("../engine/testdata/release.json")
	if err != nil {
		t.Fatal(err)
	}
	top, _ := filepath.Abs("../../../..")
	th, _ := theme.Get(themeID)
	host := engine.DemoMac()
	c := &Ctx{Release: r, Data: engine.LoadData(top), Top: top, Cache: t.TempDir(), Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
		Host: host, Mac: engine.ThisMac{MacOS: "27.2", FreeBytes: 812 * engine.GB}, Demo: true, Glyphs: style.TierUnicode, Hao: engine.Hao{Demo: true}, HaveHao: true, ReleasePath: "../engine/testdata/release.json",
		Term: engine.TermInfo{Program: "test", Profile: "true colour", UTF8: true}}
	c.SetTheme(th)
	c.Comp = NewComposition(top, r, "")
	c.Shelf = &Shelf{Dir: t.TempDir(), Home: t.TempDir(), Roots: func() []engine.Where { return nil }}
	inst := NewInstaller(ui.Options{Release: r, Data: c.Data, Host: host, Runner: engine.DryRun{}, ThisMac: c.Mac,
		Minimum: 60 * engine.GB, Styles: c.S, Now: c.Now}, c)
	return New(Options{Ctx: c, Screens: []Screen{NewHome(), NewImage(), NewImages(), inst, NewNetBoot(), NewCheck(), NewTools(), NewRelease(), NewLayers(), NewThemes(), NewSettings()},
		Start: start, PrefsPath: filepath.Join(t.TempDir(), "tui.json"), Title: "hao", ToastFor: time.Millisecond})
}

// run applies a command the way Bubble Tea would until nothing is left, dropping self-arming timers.
func run(m *Model, cmd tea.Cmd) {
	queue := []tea.Cmd{cmd}
	for steps := 0; len(queue) > 0 && steps < 5000; steps++ {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		if b, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, b...)
			continue
		}
		switch msg.(type) {
		case nil, animMsg, toastDone:
			continue
		}
		if strings.HasPrefix(typeName(msg), "cursor.") || typeName(msg) == "spinner.TickMsg" || typeName(msg) == "stopwatch.TickMsg" || typeName(msg) == "progress.FrameMsg" {
			continue
		}
		_, next := m.Update(msg)
		queue = append(queue, next)
	}
}

func typeName(v any) string { return strings.TrimPrefix(strings.TrimPrefix(fmtType(v), "*"), "") }

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "right":
			msg = tea.KeyPressMsg{Code: tea.KeyRight}
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "shift+tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
		case "ctrl+k":
			msg = tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl}
		case "ctrl+t":
			msg = tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}
		default:
			msg = tea.KeyPressMsg{Code: rune(k[0]), Text: k}
		}
		_, cmd := m.Update(msg)
		run(m, cmd)
	}
}

// Every screen, every size from the slate up to the owner's 214×47 and the review ladder's widest, a dark brand
// theme, a community theme and no colour: each frame is exactly w×h cells.
func TestGeometry(t *testing.T) {
	sizes := [][2]int{{40, 12}, {64, 18}, {80, 24}, {99, 30}, {100, 30}, {120, 36}, {156, 41}, {214, 47}, {378, 70}}
	for _, id := range []string{"hao", "gruvbox", "high-contrast"} {
		for scr := ScreenHome; scr <= ScreenSettings; scr++ {
			for _, sz := range sizes {
				m := newTest(t, scr, id)
				if id == "high-contrast" {
					m.c.NoColor = true
					m.c.SetTheme(m.c.Theme)
				}
				m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				run(m, m.Init())
				checkFrame(t, m, sz[0], sz[1], id, scr)
				if scr == ScreenRelease { // every tab
					for tab := 1; tab < len(releaseTabs); tab++ {
						press(m, "right")
						checkFrame(t, m, sz[0], sz[1], id, scr*10+tab)
					}
				}
			}
		}
	}
}

func checkFrame(t *testing.T, m *Model, w, h int, id string, scr int) {
	t.Helper()
	rows := strings.Split(m.Render(), "\n")
	if len(rows) != h {
		t.Fatalf("%s screen %d at %dx%d: %d rows", id, scr, w, h, len(rows))
	}
	for i, r := range rows {
		if n := ansi.StringWidth(r); n != w {
			t.Fatalf("%s screen %d at %dx%d: row %d is %d cells: %q", id, scr, w, h, i, n, ansi.Strip(r))
		}
	}
}

func TestOverlaysKeepGeometry(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {156, 41}, {214, 47}} {
		for _, open := range []string{"ctrl+k", "ctrl+t", "?"} {
			m := newTest(t, ScreenHome, "hao")
			m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
			run(m, m.Init())
			press(m, open)
			checkFrame(t, m, sz[0], sz[1], open, 0)
		}
	}
}

func TestNavigation(t *testing.T) {
	m := newTest(t, ScreenHome, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	if !m.inMain {
		t.Fatal("Home opens with its own keys: enter is its primary action")
	}
	press(m, "esc", "down", "down", "down", "down", "down")
	if m.active != ScreenCheck {
		t.Fatalf("five downs in the sidebar show screen %d, want Check", m.active)
	}
	press(m, "enter")
	if !m.inMain {
		t.Fatal("enter gives the screen the keys")
	}
	press(m, "esc")
	if m.inMain {
		t.Fatal("esc on a screen's start returns to the sidebar")
	}
	press(m, "9")
	if m.active != ScreenLayers {
		t.Fatalf("9 jumps to How it works, got %d", m.active)
	}
	press(m, "0")
	if m.active != ScreenThemes {
		t.Fatalf("0 jumps to the tenth screen, Themes; got %d", m.active)
	}
	// Home's primary action opens the installer at its first question.
	m = newTest(t, ScreenHome, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "1", "enter")
	if m.active != ScreenInstaller || !m.inMain {
		t.Fatalf("Home's enter opens the installer; active %d main %v", m.active, m.inMain)
	}
	if !strings.Contains(ansi.Strip(m.Render()), "Which Mac is the installer for?") {
		t.Fatal("the installer starts at its first question")
	}
	// q at the installer's first question goes home, it does not quit the app.
	press(m, "q")
	if m.active != ScreenHome || m.quitting {
		t.Fatalf("q in the installer goes home; active %d quitting %v", m.active, m.quitting)
	}
}

func TestThemeSwitchAndSave(t *testing.T) {
	m := newTest(t, ScreenThemes, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "right", "enter")
	if m.c.Theme.ID != theme.All()[1].ID {
		t.Fatalf("enter on the second card uses it; theme is %s", m.c.Theme.ID)
	}
	if p := LoadPrefs(m.o.PrefsPath); p.Theme != theme.All()[1].ID {
		t.Fatalf("the choice is kept: prefs say %q", p.Theme)
	}
	// The picker previews and esc puts the old theme back.
	press(m, "ctrl+t", "down", "down")
	if m.c.Theme.ID == theme.All()[1].ID {
		t.Fatal("moving in the picker previews the theme")
	}
	press(m, "esc")
	if m.c.Theme.ID != theme.All()[1].ID {
		t.Fatalf("esc puts the theme back; got %s", m.c.Theme.ID)
	}
}

func TestPaletteRunsACommand(t *testing.T) {
	m := newTest(t, ScreenHome, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "ctrl+k", "r", "e", "l", "e", "a", "s", "e", "enter")
	if m.active != ScreenRelease {
		t.Fatalf("typing release in the palette opens it; active %d", m.active)
	}
}

func TestCheckFinishes(t *testing.T) {
	m := newTest(t, ScreenCheck, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	out := ansi.Strip(m.Render())
	if strings.Contains(out, "Checking this Mac") {
		t.Fatal("every check reported")
	}
	for _, want := range []string{"macOS 27.2", "Apple silicon", "not checked (offline)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the Check screen shows %q", want)
		}
	}
}

func fmtType(v any) string { return strings.TrimPrefix(typeOf(v), "*") }

// During a build, one q only arms the stop: the app must not quit under a running job.
func TestQDuringBuildDoesNotQuit(t *testing.T) {
	m := newTest(t, ScreenInstaller, "hao")
	inst := m.screens[ScreenInstaller].(*Installer)
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "enter", "enter", "enter", "d", "i", "s", "k", "4")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // starts the (dry) run; do not drain it
	_ = cmd
	if _, running := inst.Progress(); !running {
		t.Skip("the dry run finished before the key; nothing to check")
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if m.quitting {
		t.Fatal("one q during a build quit the app")
	}
}
