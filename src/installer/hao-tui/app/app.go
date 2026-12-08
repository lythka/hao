package app

import (
	"fmt"
	"io"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// Screen is one sidebar entry. It draws exactly its region and gets keys only while the main region has focus.
type Screen interface {
	Title() string
	Init(c *Ctx) tea.Cmd
	Update(c *Ctx, msg tea.Msg) tea.Cmd
	View(c *Ctx, w, h int) []string
	Hints(c *Ctx) []style.Hint
	Typing() bool    // a text field has the keys: single letters are not shortcuts
	Animating() bool // something on it moves: keep the clock running
}

// Panes is a screen with more than one pane: tab and shift+tab move between them, past the last one to the sidebar.
// A screen without it is one pane.
type Panes interface {
	Panes() int
	Pane() int
	SetPane(c *Ctx, i int)
}

// The screens, in sidebar order: configure the image, build and keep images, write the installer, serve NetBoot,
// then the rest.
const (
	ScreenHome  = iota
	ScreenImage // Configure: what the image contains
	ScreenImages
	ScreenInstaller
	ScreenNetBoot
	ScreenCheck
	ScreenTools
	ScreenRelease
	ScreenLayers
	ScreenThemes
	ScreenSettings
)

// Messages any screen may send.
type (
	// GoMsg opens a screen and gives it the keys.
	GoMsg struct{ Screen int }
	// ToastMsg shows a short note in the footer for a few seconds.
	ToastMsg struct {
		Text, Kind string
	}
	// ThemeMsg applies a theme; Save keeps it for next time.
	ThemeMsg struct {
		ID   string
		Save bool
	}
	// QuitMsg leaves the app.
	QuitMsg   struct{}
	toastDone struct{ id int }
)

// Go returns a command that opens screen i.
func Go(i int) tea.Cmd { return func() tea.Msg { return GoMsg{i} } }

// Toast returns a command that shows a note.
func Toast(kind, text string) tea.Cmd { return func() tea.Msg { return ToastMsg{text, kind} } }

// Options are what main hands the app.
type Options struct {
	Ctx       *Ctx
	Screens   []Screen
	Start     int  // the screen shown after the splash
	Splash    bool // the wordmark entrance
	PrefsPath string
	Title     string        // window title
	ToastFor  time.Duration // how long a toast stays; 0 is three seconds
	Commands  []list.Item   // more palette entries (Command)
}

// Command is a palette entry for Options.Commands.
func Command(title, group string, run func() tea.Cmd) list.Item {
	return command{title: title, group: group, run: run}
}

// Model is the root: the only owner of terminal modes, the theme, overlays and focus.
type Model struct {
	o       Options
	c       *Ctx
	w, h    int
	screens []Screen
	inited  []bool
	active  int
	nav     list.Model // the sidebar: a Bubbles list of the screens (its cursor is the row the keys are on)
	inMain  bool       // the main region has the keys, not the sidebar

	navMark Spring // the sidebar marker glides between rows
	enter   Spring // a screen slides in when it opens: 0 just opened, 1 settled
	splash  *splash
	ticking bool

	pal      *list.Model // the command palette, while open
	picker   *picker
	help     bool
	toast    string
	toastK   string
	toastID  int
	quitting bool
	away     bool                 // the window lost focus
	hits     *lipgloss.Compositor // what each region of the last frame is, for clicks
	palX     int                  // where the palette box was drawn, for the cursor
	palY     int
	pickX    int // and the theme picker's
	pickY    int
}

// New builds the app at its splash, or at its first screen.
func New(o Options) *Model {
	m := &Model{o: o, c: o.Ctx, screens: o.Screens, inited: make([]bool, len(o.Screens))}
	m.active = o.Start
	var items []list.Item
	for _, s := range o.Screens {
		items = append(items, command{title: s.Title()})
	}
	m.nav = list.New(items, navDelegate{m}, sideW, len(items)+2) // the list keeps a row for its hidden status line
	m.nav.SetShowTitle(false)
	m.nav.SetShowHelp(false)
	m.nav.SetShowStatusBar(false)
	m.nav.SetShowPagination(false)
	m.nav.SetFilteringEnabled(false)
	m.nav.InfiniteScrolling = true
	m.nav.Select(o.Start)
	m.inMain = true // every screen opens with its own keys; esc reaches the sidebar
	m.navMark = NewSpring(float64(o.Start))
	m.enter = NewSpring(1)
	if o.Splash && o.Ctx.Motion {
		m.splash = newSplash()
	}
	return m
}

type (
	openPickerMsg struct{}
	motionMsg     struct{}
	helpMsg       struct{}
)

func (m *Model) cycleTheme(dir int) tea.Cmd {
	all := theme.All()
	i := (theme.Index(m.c.Theme.ID) + dir + len(all)) % len(all)
	id := all[i].ID
	return func() tea.Msg { return ThemeMsg{ID: id, Save: true} }
}

// Init starts the first screen and the clock when the splash plays.
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.open(m.active)}
	if m.splash != nil {
		cmds = append(cmds, m.wake())
	}
	return tea.Batch(cmds...)
}

func (m *Model) open(i int) tea.Cmd {
	if i < 0 || i >= len(m.screens) || m.inited[i] {
		return nil
	}
	m.inited[i] = true
	return m.screens[i].Init(m.c)
}

// wake starts the animation clock unless it is already running.
func (m *Model) wake() tea.Cmd {
	if m.ticking {
		return nil
	}
	m.ticking = true
	return animTick()
}

func (m *Model) moving() bool {
	if m.away && m.splash == nil { // in the background nothing animates; counts and bars still update on events
		return false
	}
	if m.splash != nil {
		return true
	}
	if m.navMark.Pos != m.navMark.To || m.enter.Pos != m.enter.To {
		return true
	}
	for i, s := range m.screens {
		if (i == m.active || m.inited[i]) && s.Animating() {
			return true
		}
	}
	return false
}

// Update routes each message once: the clock, window size, app messages, then keys by focus.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.c.Term.Width, m.c.Term.Height = msg.Width, msg.Height
		return m, nil
	case animMsg:
		m.ticking = false
		m.c.frame++
		if m.splash != nil && m.splash.step(m.c) {
			m.splash = nil
		}
		m.navMark.Step(m.c.Motion)
		m.enter.Step(m.c.Motion)
		var cmds []tea.Cmd
		for i, s := range m.screens {
			if m.inited[i] {
				cmds = append(cmds, s.Update(m.c, msg))
			}
		}
		if m.moving() {
			cmds = append(cmds, m.wake())
		}
		return m, tea.Batch(cmds...)
	case tea.BlurMsg:
		m.away = true
		return m, nil
	case tea.FocusMsg:
		m.away = false
		return m, m.wake()
	case GoMsg:
		return m, tea.Batch(m.goTo(msg.Screen, true), m.wake())
	case ToastMsg:
		m.toastID++
		m.toast, m.toastK = msg.Text, msg.Kind
		id := m.toastID
		d := m.o.ToastFor
		if d == 0 {
			d = 3 * time.Second
		}
		return m, tea.Tick(d, func(time.Time) tea.Msg { return toastDone{id} })
	case toastDone:
		if msg.id == m.toastID {
			m.toast = ""
		}
		return m, nil
	case ThemeMsg:
		th, ok := theme.Get(msg.ID)
		if !ok {
			return m, Toast("warn", "no theme called "+msg.ID)
		}
		m.c.SetTheme(th)
		for _, s := range m.screens {
			if t, ok := s.(interface{ Restyle(*Ctx) }); ok {
				t.Restyle(m.c)
			}
		}
		if msg.Save {
			p := LoadPrefs(m.o.PrefsPath)
			p.Theme = th.ID
			if err := SavePrefs(m.o.PrefsPath, p); err != nil {
				return m, Toast("warn", "theme applied; it could not be saved: "+err.Error())
			}
		}
		return m, nil
	case openPickerMsg:
		return m, m.openPicker()
	case motionMsg:
		m.c.Motion = !m.c.Motion
		p := LoadPrefs(m.o.PrefsPath)
		v := m.c.Motion
		p.Motion = &v
		_ = SavePrefs(m.o.PrefsPath, p)
		if m.c.Motion {
			return m, Toast("ok", "motion on")
		}
		return m, Toast("ok", "motion off: counts, bars and times stay")
	case helpMsg:
		m.help = true
		return m, nil
	case settingsDone:
		m.c.Motion, m.c.Glyphs = msg.motion, msg.tier
		th, _ := theme.Get(msg.theme)
		m.c.SetTheme(th)
		for _, s := range m.screens {
			if t, ok := s.(interface{ Restyle(*Ctx) }); ok {
				t.Restyle(m.c)
			}
		}
		p := LoadPrefs(m.o.PrefsPath)
		p.Theme, p.Motion, p.Glyphs = th.ID, &msg.motion, map[bool]string{true: "unicode", false: "box"}[msg.tier == style.TierUnicode]
		if err := SavePrefs(m.o.PrefsPath, p); err != nil {
			return m, Toast("warn", "applied; it could not be saved: "+err.Error())
		}
		return m, Toast("ok", "settings saved")
	case QuitMsg:
		m.quitting = true
		return m, tea.Quit
	case tea.MouseClickMsg:
		return m, m.click(msg)
	case tea.MouseWheelMsg:
		if m.inMain {
			return m, m.screens[m.active].Update(m.c, msg)
		}
		return m, nil
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	// Everything else (command results, a text field's blink) goes to every opened screen: results apply to
	// whatever has focus, and a screen ignores what is not its own.
	var cmds []tea.Cmd
	if m.pal != nil { // the filter's matches arrive as a message
		l, cmd := m.pal.Update(msg)
		m.pal = &l
		cmds = append(cmds, cmd)
	}
	for i, s := range m.screens {
		if m.inited[i] {
			cmds = append(cmds, s.Update(m.c, msg))
		}
	}
	if m.moving() {
		cmds = append(cmds, m.wake())
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) goTo(i int, focus bool) tea.Cmd {
	if i < 0 || i >= len(m.screens) {
		return nil
	}
	m.slide(i)
	m.active = i
	m.nav.Select(i)
	m.navMark.Aim(float64(i), m.c.Motion)
	m.inMain = focus
	return m.open(i)
}

// slide starts the entrance of screen I when it is not the one showing.
func (m *Model) slide(i int) {
	if i != m.active {
		m.enter = NewSpring(0)
		m.enter.Aim(1, m.c.Motion)
	}
}

// pane moves the focus one pane on (dir 1) or back (-1): through the screen's panes, then the sidebar, then round.
func (m *Model) pane(dir int) tea.Cmd {
	scr := m.screens[m.active]
	n, at := 1, 0
	p, ok := scr.(Panes)
	if ok {
		n, at = max(1, p.Panes()), p.Pane()
	}
	switch {
	case !m.inMain && dir > 0:
		m.inMain = true
		at = 0
	case !m.inMain:
		m.inMain = true
		at = n - 1
	case at+dir < 0 || at+dir >= n:
		m.inMain = false
		return m.wake()
	default:
		at += dir
	}
	if ok {
		p.SetPane(m.c, at)
	}
	return m.wake()
}

// key routes a key once: ctrl+c, the splash, overlays, global shortcuts, then the sidebar or the screen.
func (m *Model) key(k tea.KeyPressMsg) tea.Cmd {
	ks := k.String()
	scr := m.screens[m.active]
	if ks == "ctrl+c" {
		if m.inMain {
			if c, ok := scr.(interface{ Stop(*Ctx) tea.Cmd }); ok { // a running build stops safely first
				if cmd := c.Stop(m.c); cmd != nil {
					return cmd
				}
			}
		}
		m.quitting = true
		return tea.Quit
	}
	if m.splash != nil {
		m.splash = nil
		return nil
	}
	if m.pal != nil {
		return m.paletteKey(k)
	}
	if m.picker != nil {
		return m.pickerKey(k)
	}
	if m.help {
		if ks == "?" || ks == "esc" || ks == "q" {
			m.help = false
		}
		return nil
	}
	typing := m.inMain && scr.Typing()
	switch ks {
	case "ctrl+k":
		return m.openPalette()
	case "ctrl+t":
		return m.openPicker()
	case "ctrl+]":
		return m.cycleTheme(+1)
	case "ctrl+\\":
		return m.cycleTheme(-1)
	}
	if !typing {
		switch ks {
		case "?":
			m.help = true
			return nil
		case "1", "2", "3", "4", "5", "6", "7", "8", "9", "0":
			if i := (int(ks[0]-'0') + 9) % 10; i < len(m.screens) {
				return tea.Batch(m.goTo(i, true), m.wake())
			}
		}
	}
	if !typing && (ks == "tab" || ks == "shift+tab") {
		return m.pane(map[string]int{"tab": 1, "shift+tab": -1}[ks])
	}
	if !m.inMain {
		switch ks {
		case "up", "k":
			m.nav.CursorUp()
		case "down", "j":
			m.nav.CursorDown()
		case "enter", "right", "l", "space":
			return tea.Batch(m.goTo(m.nav.Index(), true), m.wake())
		case "q", "esc":
			m.quitting = true
			return tea.Quit
		default:
			return nil
		}
		m.slide(m.nav.Index())
		m.active = m.nav.Index()
		m.navMark.Aim(float64(m.active), m.c.Motion)
		return tea.Batch(m.open(m.active), m.wake())
	}
	// The main region: the screen first; esc it does not use returns to the sidebar.
	cmd := scr.Update(m.c, k)
	_, ownsQ := scr.(interface{ OwnsQuit() })
	if cmd == nil && !typing && ks == "q" && !ownsQ { // q quits wherever a screen does not use it
		m.quitting = true
		return tea.Quit
	}
	if cmd == nil && !typing && ks == "esc" {
		if b, ok := scr.(interface{ AtStart() bool }); !ok || b.AtStart() {
			m.inMain = false
		}
	}
	return tea.Batch(cmd, m.wake())
}

// click asks the hit layers drawn with the last frame what is under the pointer: a sidebar row or tab opens its
// screen, a palette or picker row runs or previews; anything else goes to the screen.
func (m *Model) click(msg tea.MouseClickMsg) tea.Cmd {
	mouse := msg.Mouse()
	if m.hits == nil {
		return nil
	}
	id := m.hits.Hit(mouse.X, mouse.Y).ID()
	var i int
	switch {
	case scanID(id, "go.%d", &i):
		return tea.Batch(m.goTo(i, true), m.wake())
	case scanID(id, "row.%d", &i) && m.pal != nil:
		m.pal.Select(i)
		return m.paletteKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	case scanID(id, "row.%d", &i) && m.picker != nil:
		m.picker.list.Select(i)
		return m.pickerKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	case m.pal != nil || m.picker != nil || m.help:
		return nil
	}
	m.inMain = true
	return m.screens[m.active].Update(m.c, msg)
}

func scanID(id, format string, v *int) bool {
	_, err := fmt.Sscanf(id, format, v)
	return err == nil
}

// hitbox is an invisible w×h layer at x, y that only answers hit tests.
func hitbox(id string, x, y, w, h int) *lipgloss.Layer {
	row := strings.Repeat(" ", max(1, w))
	return lipgloss.NewLayer(strings.TrimSuffix(strings.Repeat(row+"\n", max(1, h)), "\n")).X(x).Y(y).ID(id)
}

// layout is where the shell puts things for the current size.
type shellLayout struct {
	top, side, mainX, mainW, mainH int
}

const (
	sideW  = 22
	navTop = 1 // the sidebar's first entry, below a blank row
)

func (m *Model) layout() shellLayout {
	l := shellLayout{top: 2}
	if m.w >= 100 {
		l.side = sideW
		l.mainX = sideW + 3
	} else {
		l.mainX = 2
		l.top = 3 // a row of tabs under the header
	}
	l.mainW = max(1, m.w-l.mainX-2)
	l.mainH = max(1, m.h-l.top-1)
	return l
}

// Minimum size; below it a slate asks for room.
const minW, minH = 64, 18

// View is the one place terminal modes are declared.
func (m *Model) View() tea.View {
	v := tea.NewView(m.Render())
	if m.pal != nil {
		v.Cursor = m.paletteCursor()
	}
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = true // the clock rests while the window is in the background
	// Tell ctrl+] and ctrl+\ from esc and friends where the terminal can (kitty keyboard protocol).
	v.KeyboardEnhancements = tea.KeyboardEnhancements{ReportAlternateKeys: true}
	v.WindowTitle = m.o.Title
	v.ProgramStatus = &tea.ProgramStatus{State: tea.ProgramStateIdle, App: "hao", Title: "hao"}
	for _, scr := range m.screens { // a build keeps its progress in the tab and Dock on every screen
		if p, ok := scr.(interface{ Status() *tea.ProgramStatus }); ok && p.Status() != nil {
			v.ProgramStatus = p.Status() // working, waiting on the erase question, done or failed
		}
		if p, ok := scr.(interface{ Progress() (int, bool) }); ok {
			if pct, running := p.Progress(); running {
				v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, pct)
				v.WindowTitle += fmt.Sprintf(" · making the installer %d%%", pct)
			}
		}
	}
	if !m.c.NoColor {
		v.BackgroundColor = lipgloss.Color(m.c.Theme.Tokens.BG)
		v.ForegroundColor = lipgloss.Color(m.c.Theme.Tokens.Text)
	}
	return v
}

// Render returns exactly w×h cells.
func (m *Model) Render() string {
	if m.w == 0 || m.h == 0 {
		return ""
	}
	s := m.c.S
	if m.w < minW || m.h < minH {
		return slate(m.c, m.w, m.h)
	}
	if m.splash != nil {
		return m.splash.view(m.c, m.w, m.h)
	}
	l := m.layout()
	rows := make([]string, 0, m.h)
	rows = append(rows, m.header())
	rows = append(rows, Strip(m.c, m.w, 1, ruleGlyph(s)))
	scr := m.screens[m.active]
	body := m.slid(box(scr.View(m.c, l.mainW, l.mainH), l.mainW, l.mainH, s.Base), l.mainW)
	if l.side > 0 {
		side := m.sidebar(l.mainH)
		at := navTop + int(m.navMark.Pos+0.5) // the open screen's row: the rule lights there, following the marker
		for i := 0; i < l.mainH; i++ {
			sep := s.Separator.Render(s.Glyphs.VRule)
			if i == at && m.inMain {
				sep = s.Focus.Render(s.Glyphs.VRule)
			}
			rows = append(rows, side[i]+s.Base.Render(" ")+sep+s.Base.Render(" ")+body[i]+s.Base.Render("  "))
		}
	} else {
		rows = append(rows, fit(m.tabs(), m.w, s.Base))
		for i := 0; i < l.mainH; i++ {
			rows = append(rows, s.Base.Render("  ")+body[i]+s.Base.Render("  "))
		}
	}
	rows = append(rows, m.footer())
	screen := strings.Join(rows, "\n")
	m.hits = lipgloss.NewCompositor(hitbox("main", l.mainX, l.top, l.mainW, l.mainH))
	if l.side > 0 {
		for i := range m.screens {
			m.hits.AddLayers(hitbox(fmt.Sprintf("go.%d", i), 0, l.top+navTop+i, sideW, 1).Z(1))
		}
	} else {
		m.hits.AddLayers(m.tabHits(l.top)...)
	}
	switch {
	case m.pal != nil:
		screen = m.overlayPalette(screen)
		m.hits.AddLayers(m.rowHits(m.pal, m.palX+3+m.pal.Styles.TitleBar.GetPaddingLeft()-2, m.palY+2+2+2)...)
	case m.picker != nil:
		screen = m.overlayPicker(screen)
		m.hits.AddLayers(m.rowHits(&m.picker.list, m.pickX+3, m.pickY+2+2)...)
	case m.help:
		screen = m.overlayHelp(screen)
	}
	return screen
}

// slid shifts the body right while a screen enters (up to six columns, settling on the spring), cut to w.
func (m *Model) slid(body []string, w int) []string {
	off := int((1-m.enter.Pos)*6 + 0.5)
	if !m.c.Motion || off <= 0 {
		return body
	}
	pad := m.c.S.Base.Render(strings.Repeat(" ", off))
	for i := range body {
		body[i] = ansi.Truncate(pad+body[i], w, "")
	}
	return body
}

// ruleGlyph is the header's thin provenance rule: the strip as a hairline.
func ruleGlyph(s style.Styles) string {
	if s.Glyphs.Tier < style.TierUnicode {
		return "-"
	}
	return "▔"
}

func stripGlyph(s style.Styles) string {
	if s.Glyphs.Tier < style.TierUnicode {
		return "="
	}
	return "▀"
}

func (m *Model) header() string {
	s := m.c.S
	left := s.Base.Render(" ") + SmallName(m.c) + s.Muted.Render("  macOS 27 for Intel Macs")
	if r := m.c.Release; r != nil {
		left += s.Muted.Render("  ·  ") + s.Base.Render(r.Version)
	}
	if m.c.Demo {
		left += s.Muted.Render("  ·  ") + s.Warning.Render("demo")
	}
	right := s.Muted.Render(m.c.Mac.Line() + " ")
	gap := m.w - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 2 {
		return fit(left, m.w, s.Base)
	}
	return left + s.Base.Render(strings.Repeat(" ", gap)) + right
}

// sidebar is the screens with the focus marker, then this release, then the theme.
func (m *Model) sidebar(h int) []string {
	s := m.c.S
	lines := append([]string{""}, strings.Split(m.nav.View(), "\n")...)
	foot := []string{}
	if r := m.c.Release; r != nil {
		foot = append(foot, s.Muted.Render(" Release"), s.Base.Render(" "+r.Version))
		sig := "signed"
		if !r.Signed() {
			sig = "not signed"
		}
		foot = append(foot, s.Muted.Render(" "+r.Channel+" · "+sig), "")
	}
	sw := ""
	for _, o := range m.c.Theme.Origins {
		sw += lipgloss.NewStyle().Foreground(lipgloss.Color(o)).Background(lipgloss.Color(m.c.Theme.Tokens.BG)).Render("■")
	}
	if m.c.NoColor {
		sw = "■■■■"
	}
	foot = append(foot, s.Base.Render(" ")+sw+s.Muted.Render(" "+m.c.Theme.Name))
	for len(lines)+len(foot) < h {
		lines = append(lines, "")
	}
	lines = append(lines, foot...)
	return box(lines, sideW, h, s.Base)
}

// navDelegate draws a sidebar row: the focus marker on the open screen (gliding on its spring while it moves), the
// row the keys are on filled while the sidebar has them, the rest muted.
type navDelegate struct{ m *Model }

func (d navDelegate) Height() int                         { return 1 }
func (d navDelegate) Spacing() int                        { return 0 }
func (d navDelegate) Update(tea.Msg, *list.Model) tea.Cmd { return nil }
func (d navDelegate) Render(w io.Writer, l list.Model, i int, it list.Item) {
	m, s := d.m, d.m.c.S
	name := " " + it.(command).title
	mark := int(m.navMark.Pos + 0.5)
	var row string
	switch {
	case i == m.active && !m.inMain:
		row = s.Focus.Render(s.Glyphs.Focus) + s.Selected.Render(fit(name, sideW-1, s.Selected))
	case i == m.active:
		row = s.Focus.Render(s.Glyphs.Focus) + s.Title.Render(fit(name, sideW-1, s.Base))
	case i == l.Index() && !m.inMain:
		row = s.Muted.Render(s.Glyphs.Focus) + s.Base.Render(fit(name, sideW-1, s.Base))
	case i == mark && m.c.Motion && m.navMark.Pos != m.navMark.To:
		row = s.Focus.Render(s.Glyphs.Focus) + s.Muted.Render(fit(name, sideW-1, s.Base))
	default:
		row = s.Base.Render(" ") + s.Muted.Render(fit(name, sideW-1, s.Base))
	}
	fmt.Fprint(w, row)
}

// tabName is a screen's name in the narrow layout's tab row.
func tabName(scr Screen) string {
	short := map[string]string{"Make installer": "Make", "How it works": "How"}
	if v, ok := short[scr.Title()]; ok {
		return v
	}
	return scr.Title()
}

// tabHits are the tab row's click targets: each name with its padding.
func (m *Model) tabHits(y int) []*lipgloss.Layer {
	var out []*lipgloss.Layer
	x := 1
	for i, scr := range m.screens {
		n := ansi.StringWidth(tabName(scr)) + 2
		out = append(out, hitbox(fmt.Sprintf("go.%d", i), x, y, n, 1).Z(1))
		x += n + 1
	}
	return out
}

// tabs is the narrow layout's row of screen names.
func (m *Model) tabs() string {
	s := m.c.S
	out := s.Base.Render(" ")
	for i, scr := range m.screens {
		t := " " + tabName(scr) + " "
		if i == m.active {
			out += s.Action.Render(t)
		} else {
			out += s.Muted.Render(t)
		}
		out += s.Base.Render(" ")
	}
	return out
}

func (m *Model) footer() string {
	s := m.c.S
	if m.toast != "" {
		return fit(s.Base.Render(" ")+glyph(s, engine.ParseState(m.toastK))+s.Base.Render(" "+m.toast), m.w, s.Base)
	}
	var hints []style.Hint
	switch {
	case m.pal != nil:
		hints = []style.Hint{{Keys: "↑↓", Action: "move"}, {Keys: "enter", Action: "run", Weight: 1}, {Keys: "esc", Action: "close", Weight: 2}}
	case m.help:
		hints = []style.Hint{{Keys: "?", Action: "close"}}
	case m.picker != nil:
		hints = []style.Hint{{Keys: "↑↓", Action: "preview"}, {Keys: "enter", Action: "keep", Weight: 1}, {Keys: "esc", Action: "put back", Weight: 2}}
	case !m.inMain:
		hints = []style.Hint{{Keys: "↑↓", Action: "move"}, {Keys: "enter", Action: "open", Weight: 1}, {Keys: "tab", Action: "panes", Weight: 2},
			{Keys: "ctrl+k", Action: "commands", Weight: 5}, {Keys: "ctrl+t", Action: "themes", Weight: 6},
			{Keys: "?", Action: "keys", Weight: 7}, {Keys: "q", Action: "quit", Weight: 8}}
	default:
		if km, ok := m.screens[m.active].(interface{ Keys() help.KeyMap }); ok { // the screen's own key map
			b := append(km.Keys().ShortHelp(), appKeys...)
			return fit(s.Base.Render(" ")+helpModel(m.c, s, m.w-2).ShortHelpView(b), m.w, s.Base)
		}
		hints = append(hints, m.screens[m.active].Hints(m.c)...)
		if !m.screens[m.active].Typing() { // a field has tab while it is open
			hints = append(hints, style.Hint{Keys: "tab", Action: "next pane", Weight: 5})
		}
		hints = append(hints, style.Hint{Keys: "ctrl+k", Action: "commands", Weight: 6}, style.Hint{Keys: "?", Action: "keys", Weight: 7})
	}
	return fit(s.Base.Render(" ")+helpModel(m.c, s, m.w-2).ShortHelpView(bindings(hints)), m.w, s.Base)
}

// slate asks for a bigger window, whole words only, in the middle of the screen (lipgloss.Place).
func slate(c *Ctx, w, h int) string {
	s := c.S
	msg := strings.Join([]string{SmallName(c), "", s.Base.Render(fmt.Sprintf("hao needs %d×%d", minW, minH)),
		s.Muted.Render(fmt.Sprintf("this window is %d×%d", w, h)), "", s.Muted.Render("ctrl+c quits")}, "\n")
	return Ground(c, lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, msg, lipgloss.WithWhitespaceStyle(s.Base)), w, h, c.Theme.Tokens.BG)
}
