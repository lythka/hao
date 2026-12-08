package tui

import (
	"context"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// page is a menu entry.
type page int

const (
	pageMake page = iota
	pageImages
	pageNetBoot
)

var pageNames = []string{"Make installer", "Images", "NetBoot"}

// look is the theme and what is made of it.
type look struct {
	theme  theme.Theme
	s      style.Styles
	motion bool
}

// UI is the app's only model. It owns the screen, the dialogs and the one job.
type UI struct {
	o       Options
	ctx     context.Context
	look    look
	w, h    int
	lay     layout
	page    page
	inMenu  bool    // the menu has the keys, not the page
	marker  *spring // the menu's
	splash  *splash
	dialog  dialog.Stack
	notice  string // one line over the keys, until the next key
	focused bool   // the window is in front, as far as the terminal says
	mouse   bool   // off when somebody wants to select text with it

	make    makeFlow
	images  imagesPage
	netboot netbootPage

	run     *run // the running job, or the last one until it is put away
	runs    int
	yesno   *work.Ask // the question the "ask" dialog shows
	quits   bool      // the open "leave" dialog leaves the app, not only the job
	leaving bool      // the app closes when the job has ended

	plan    viewport.Model
	spin    spinner.Model
	spins   bool // the spinner's tick is scheduled
	frames  bool // the springs' tick is scheduled
	clock   time.Time
	outcome Outcome
}

// Outcome is how the app's last job ended, for the command's exit code and what stays in the terminal.
type Outcome struct {
	Ran     bool
	Stopped bool
	Err     error
	Result  Result
}

// New is the app at its first question. CTX ends the app's reading of drives and images, and the job.
func New(ctx context.Context, o Options) *UI {
	if o.Now == nil {
		o.Now = time.Now
	}
	m := &UI{o: o, ctx: ctx, marker: newSpring(0), plan: viewport.New(), clock: o.Now(), focused: true, mouse: true}
	m.look.motion = o.Motion
	m.setTheme(o.Theme)
	if o.Splash && o.Motion {
		m.splash = newSplash()
	}
	m.make.init(m)
	return m
}

func (m *UI) setTheme(th theme.Theme) {
	opts := []style.Option{style.WithGlyphs(m.o.Glyphs)}
	if m.o.NoColor {
		opts = append(opts, style.WithoutColor())
	}
	m.look.theme, m.look.s = th, style.New(th.Tokens, opts...)
	m.setSpinner()
	m.make.restyle(m)
}

// setSpinner chooses the spinner's frames. Without motion it is one character, once a second: the elapsed time beside it
// still counts.
func (m *UI) setSpinner() {
	sp := spinner.MiniDot
	switch {
	case !m.look.motion || m.o.NoColor:
		sp = spinner.Spinner{Frames: []string{m.look.s.Glyphs.Ellipsis}, FPS: time.Second}
	case m.o.Glyphs < style.TierUnicode:
		sp = spinner.Line
	}
	m.spin.Spinner, m.spin.Style = sp, m.look.s.Focus.UnsetBackground() // it turns on panels too
}

// Init implements tea.Model.
func (m *UI) Init() tea.Cmd {
	m.spin = spinner.New()
	m.setSpinner()
	return tea.Batch(m.make.scan(m), m.ticks())
}

// ticks schedules the clocks that are needed now and not running yet.
func (m *UI) ticks() tea.Cmd {
	var cmds []tea.Cmd
	if !m.frames && m.animating() {
		m.frames = true
		cmds = append(cmds, frame())
	}
	if !m.spins && m.waiting() {
		m.spins = true
		cmds = append(cmds, m.spin.Tick)
	}
	return tea.Batch(cmds...)
}

func (m *UI) animating() bool {
	return m.splash != nil || m.look.motion && (m.marker.moving() || m.make.anim.moving() || m.run != nil && m.run.stack.moving())
}

// waiting reports work on the screen that nothing counts.
func (m *UI) waiting() bool {
	switch {
	case m.run.running():
		return !m.run.board.Idle()
	case m.page == pageMake:
		return m.make.loading()
	case m.page == pageImages:
		return m.images.loading
	}
	return m.netboot.loading
}

// Messages that are not a page's own.
type (
	eventsMsg struct {
		run   int
		batch []work.Event
	}
	endedMsg struct {
		run int
		err error
	}
	askGoneMsg struct{ ask *work.Ask }
	savedMsg   struct{ err error }
	// HangupMsg says the window was closed or the process was told to end: the job stops, then the app.
	HangupMsg struct{}
)

// Update implements tea.Model.
func (m *UI) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	return m, tea.Batch(cmd, m.ticks())
}

func (m *UI) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.lay = newLayout(m.w, m.h)
		m.make.resize(m)
		return nil
	case frameMsg:
		m.frames = false
		if m.splash != nil && m.splash.step() {
			m.splash = nil
		}
		m.marker.step()
		m.make.anim.step()
		if m.run != nil {
			m.run.stack.step()
		}
		return nil
	case spinner.TickMsg:
		m.spins, m.clock = false, m.o.Now()
		if !m.waiting() {
			return nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		m.spins = cmd != nil
		return cmd
	case eventsMsg:
		return m.events(msg)
	case endedMsg:
		return m.ended(msg)
	case askGoneMsg:
		m.askGone(msg.ask)
		return nil
	case savedMsg:
		if msg.err != nil {
			m.notice = "The look could not be kept for next time: " + msg.err.Error()
		}
		return nil
	case drivesMsg, briefMsg, recheckMsg:
		return m.make.result(m, msg)
	case imagesMsg:
		m.images.result(msg)
		return nil
	case cablesMsg:
		m.netboot.result(msg)
		return nil
	case HangupMsg, tea.InterruptMsg:
		return m.hangup()
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return nil
		}
		m.notice = ""
		return m.click(msg.X, msg.Y)
	case tea.MouseWheelMsg:
		return m.wheel(msg)
	case tea.MouseMsg:
		return nil
	case tea.FocusMsg, tea.BlurMsg:
		_, m.focused = msg.(tea.FocusMsg)
		return nil
	}
	if m.dialog.Top() != nil { // a paste, or a message of the dialog's own control
		return m.answer(msg)
	}
	return nil
}

// key gives a key to the first that wants it: leaving, the splash, the top dialog, the app's own keys, the page.
func (m *UI) key(k tea.KeyPressMsg) tea.Cmd {
	m.notice = ""
	s := k.String()
	if s == "ctrl+c" {
		if d, ok := m.dialog.Get("leave").(*dialog.Confirm); ok && d.Waits() && m.quits {
			return m.leave(true)
		} else if ok && !d.Waits() {
			m.leaving = true // it is stopping already: close the app too
			return nil
		}
		return m.quit()
	}
	if m.splash != nil {
		m.splash = nil
		return nil
	}
	if !m.lay.fits {
		return nil // nothing that cannot be seen can be answered
	}
	if m.dialog.Top() != nil {
		return m.answer(k)
	}
	switch s {
	case "q":
		return m.quit()
	case "ctrl+k":
		m.dialog.Push(m.commands())
		return nil
	case "?":
		m.dialog.Push(&dialog.Help{Groups: m.fullKeys()})
		return nil
	case "tab", "shift+tab": // the menu, the page; a running job has two panes of its own
		if r := m.run; r.running() && r.page == m.page && !r.showLog {
			if !m.inMenu && r.cross(s == "tab") {
				return nil
			}
			if m.inMenu {
				r.cross(s != "tab")
			}
		}
		m.toMenu(!m.inMenu)
		return nil
	case "1", "2", "3":
		m.toMenu(false)
		return m.open(page(s[0] - '1'))
	}
	if m.inMenu {
		switch s {
		case "up", "left", "k":
			return m.open(max(0, m.page-1))
		case "down", "right", "j":
			return m.open(min(page(len(pageNames)-1), m.page+1))
		case "enter", "esc", "space":
			m.toMenu(false)
		}
		return nil
	}
	if m.run != nil && m.run.page == m.page {
		return m.runKey(k)
	}
	switch m.page {
	case pageMake:
		return m.make.key(m, k)
	case pageImages:
		return m.images.key(m, k)
	}
	return m.netboot.key(m, k)
}

// toMenu gives the keys to the menu, or back to the page.
func (m *UI) toMenu(on bool) {
	m.inMenu = on
	for _, q := range []*huh.Select[int]{m.make.macQ, m.make.driveQ} {
		switch {
		case q == nil:
		case on:
			q.Blur()
		default:
			q.Focus()
		}
	}
}

// open shows a page, and reads again what it lists.
func (m *UI) open(p page) tea.Cmd {
	m.page = p
	m.marker.aim(float64(p), m.look.motion)
	switch {
	case m.run != nil && m.run.page == p:
	case p == pageImages:
		return m.images.read(m)
	case p == pageNetBoot:
		return tea.Batch(m.netboot.read(m), m.images.read(m))
	}
	return nil
}

// answer gives MSG to the top dialog and does what it wants.
func (m *UI) answer(msg tea.Msg) tea.Cmd {
	d := m.dialog.Top()
	act, cmd := d.Update(msg)
	switch act := act.(type) {
	case dialog.Close:
		return tea.Batch(cmd, m.closed(d.ID()))
	case dialog.Answer:
		return tea.Batch(cmd, m.answered(d.ID(), act.Yes))
	case dialog.Text:
		return tea.Batch(cmd, m.typed(d.(*dialog.Typed), act.Value))
	case dialog.Chose:
		m.dialog.Remove(d.ID())
		if d.ID() == "theme" {
			m.notice = "Theme: " + m.look.theme.Name
			return tea.Batch(cmd, m.save())
		}
		return tea.Batch(cmd, m.command(act.Item))
	case dialog.Moved:
		if d.ID() == "theme" { // the app behind the list is the preview
			th, _ := theme.Get(act.Item)
			m.setTheme(th)
		}
	}
	return cmd
}

func (m *UI) closed(id string) tea.Cmd {
	d := m.dialog.Get(id)
	m.dialog.Remove(id)
	switch id {
	case "theme":
		m.setTheme(m.o.Theme)
	case "ask":
		m.yesno.Cancel()
		m.yesno = nil
	case "erase":
		if d.(*dialog.Typed).Refused() { // the drive is not the one that was chosen: choose again
			m.make.stage = stageDrive
			return m.make.scan(m)
		}
	}
	return nil
}

func (m *UI) answered(id string, yes bool) tea.Cmd {
	if id == "leave" {
		return m.leave(yes)
	}
	m.dialog.Remove(id)
	m.yesno.Yes(yes)
	m.yesno = nil
	return nil
}

func (m *UI) typed(d *dialog.Typed, text string) tea.Cmd {
	switch d.ID() {
	case "erase":
		return m.make.confirmed(m, d)
	case "model":
		m.dialog.Remove(d.ID())
		return m.make.model(m, text)
	}
	m.dialog.Remove(d.ID())
	if d.ID() == "build" {
		return m.begin(m.o.Images.Build(text), pageImages)
	}
	if im := m.images.current(); im != nil {
		return m.begin(m.o.Images.Delete(*im), pageImages)
	}
	return nil
}

// save keeps the look for next time.
func (m *UI) save() tea.Cmd {
	m.o.Theme = m.look.theme
	if m.o.Save == nil {
		return nil
	}
	motion, save := m.look.motion, m.o.Save
	p := Prefs{Theme: m.look.theme.ID, Motion: &motion}
	return func() tea.Msg { return savedMsg{save(p)} }
}

// Outcome is how the last job ended.
func (m *UI) Outcome() Outcome { return m.outcome }

// Show puts T on the screen as EVENTS tell it, without a job: for pictures of a moment in a run.
func (m *UI) Show(t Task, events []work.Event) {
	m.runs++
	m.run = &run{id: m.runs, page: m.page, task: t, part: -1}
	m.events(eventsMsg{m.runs, events})
	m.run.settle(false)
	if m.run.board.Finished {
		m.ended(endedMsg{m.runs, m.run.board.Err})
	}
}

// Job is the running job, or nil: what the program waits for before it exits.
func (m *UI) Job() *work.Job {
	if m.run.running() {
		return m.run.job
	}
	return nil
}

// problems are the checks that are not fine, and whether one of them stops the work.
func problems(checks []engine.Check) (out []engine.Check, stops bool) {
	for _, c := range checks {
		if c.State == engine.Warn || c.State == engine.Fail {
			out = append(out, c)
			stops = stops || c.State == engine.Fail
		}
	}
	return out, stops
}
