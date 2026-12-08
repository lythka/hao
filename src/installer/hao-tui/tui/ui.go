package tui

import (
	"context"
	"strconv"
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
	pageConfigure
	pageUpdate
)

var (
	pageNames = []string{"Make installer", "Images", "NetBoot", "Configure", "Update"}
	pageIDs   = []string{"make", "images", "netboot", "configure", "update"}
)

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
	notice  string // one line in place of the keys, until the next key
	focused bool   // the window is in front, as far as the terminal says
	mouse   bool   // off when somebody wants to select text with it

	make      makeFlow
	images    imagesPage
	netboot   netbootPage
	configure configurePage
	updates   updatePage

	run     *run // the running job, or the last one until it is put away
	runs    int
	yesno   *work.Ask // the question the "ask" dialog shows
	quits   bool      // stopping the job also closes the app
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
	m := &UI{o: o, ctx: ctx, marker: newSpring(0), plan: viewport.New(), clock: o.Now(), focused: true, mouse: !o.NoMouse}
	m.look.motion = o.Motion
	m.configure.init()
	m.updates.init(o.Version)
	m.setTheme(o.Theme)
	if o.Splash && o.Motion {
		m.splash = newSplash()
	}
	m.make.init(m)
	m.netboot.rows = newPicker(nil)
	m.setFor(o.For)
	m.netboot.preselect(m)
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
	m.configure.refresh(m)
}

// setFor makes MODEL the Mac hao is set up for: the first question starts on it. It can still be changed there.
func (m *UI) setFor(model string) {
	m.o.For = model
	f := &m.make
	for i, c := range f.macs {
		if model != "" && c.Model == model && c.Kind != "other" {
			f.mac = i
			f.restyle(m)
			m.configure.refresh(m)
			return
		}
	}
	for i, c := range f.macs {
		if model != "" && c.Kind == "other" {
			f.mac, f.typed = i, model
		}
	}
	f.restyle(m)
	m.configure.refresh(m)
}

// forMac is the Mac hao is set up for as an answer of the first question, and whether there is one.
func (m *UI) forMac() (engine.Choice, bool) {
	for _, c := range m.make.macs {
		if m.o.For != "" && c.Model == m.o.For && c.Kind != "other" {
			return c, true
		}
	}
	for _, c := range m.make.macs {
		if m.o.For != "" && c.Kind == "other" {
			c.Model = m.o.For
			return c, true
		}
	}
	return engine.Choice{}, false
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
	case m.page == pageConfigure:
		return m.configure.loading
	case m.page == pageUpdate:
		return m.updates.asking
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
		r := m.run
		cmd := m.ended(msg)
		m.updates.ended(r)
		return cmd
	case askGoneMsg:
		m.askGone(msg.ask)
		return nil
	case savedMsg:
		if msg.err != nil {
			m.notice = "The settings could not be kept for next time: " + msg.err.Error()
		}
		return nil
	case drivesMsg, briefMsg, recheckMsg:
		return m.make.result(m, msg)
	case imagesMsg:
		m.images.result(m, msg)
		m.netboot.preselect(m)
		return nil
	case cablesMsg:
		m.netboot.result(msg)
		return nil
	case keptMsg:
		m.configure.result(m, msg)
		return nil
	case newerMsg:
		m.updates.result(msg, m.o.Version)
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
		if d, ok := m.dialog.Get("leave").(*dialog.Confirm); ok && d.Waits() {
			m.quits = true // the second ctrl+c is the answer: stop and quit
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
		m.dialog.Push(dialog.NewList("find", "Find", "go there", m.finds(), "", true))
		return nil
	case "?":
		m.dialog.Push(&dialog.Help{Groups: m.fullKeys()})
		return nil
	case "tab", "shift+tab":
		fwd := s == "tab"
		if m.inMenu {
			m.toMenu(false)
			m.enterPane(fwd)
			return nil
		}
		if !m.crossPane(fwd) {
			m.toMenu(true)
		}
		return nil
	case "1", "2", "3", "4", "5":
		m.toMenu(false)
		return m.open(page(s[0] - '1'))
	case "l":
		if m.run != nil {
			m.run.showLog = !m.run.showLog || m.run.page != m.page
			return m.open(m.run.page)
		}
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
	case pageConfigure:
		return m.configure.key(m, k)
	case pageUpdate:
		return m.updates.key(m, k)
	}
	return m.netboot.key(m, k)
}

// nextPane reports a pane on the page that tab goes to before the menu.
func (m *UI) nextPane() bool {
	if r := m.run; r != nil && r.page == m.page {
		get := files(&r.board)
		return r.running() && !r.showLog && !r.inStack(get) && len(r.board.Layers()) > 0
	}
	return m.page == pageImages && !m.images.right && m.images.current() != nil
}

// crossPane moves to the page's other pane, forward or back, and reports false when there is none that way.
func (m *UI) crossPane(fwd bool) bool {
	if r := m.run; r != nil && r.page == m.page {
		return r.running() && !r.showLog && r.cross(fwd)
	}
	if m.page == pageImages {
		return m.images.cross(fwd)
	}
	return false
}

// enterPane gives the keys to the page from the menu: to its first pane going forward, its last going back.
func (m *UI) enterPane(fwd bool) {
	if r := m.run; r != nil && r.page == m.page {
		if r.running() && !r.showLog {
			r.cross(!fwd)
		}
		return
	}
	if m.page == pageImages {
		m.images.cross(!fwd)
	}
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
	at := float64(p)
	if p >= pageConfigure {
		at++ // the menu's gap
	}
	m.marker.aim(at, m.look.motion)
	switch {
	case m.run != nil && m.run.page == p:
	case p == pageImages:
		return m.images.read(m)
	case p == pageNetBoot:
		return tea.Batch(m.netboot.read(m), m.images.read(m))
	case p == pageConfigure:
		return m.configure.read(m)
	case p == pageUpdate && m.updates.newer == nil && m.updates.err == nil:
		return m.updates.ask(m)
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
		return tea.Batch(cmd, m.chose(d.ID(), act.Item))
	case dialog.Moved:
		if d.ID() == "theme" { // the app behind the list is the preview
			th, _ := theme.Get(act.Item)
			m.setTheme(th)
		}
	}
	return cmd
}

// chose is ITEM of the list ID.
func (m *UI) chose(id, item string) tea.Cmd {
	switch id {
	case "theme":
		m.o.Theme = m.look.theme
		return m.save()
	case "find":
		return m.find(item)
	case "mac":
		i, _ := strconv.Atoi(item)
		c := m.make.macs[i]
		if c.Kind == "other" { // its name is typed, as in the first question
			m.askModel("for", m.make.typed)
			return nil
		}
		m.setFor(c.Model)
		return m.save()
	case "build-mac":
		i, _ := strconv.Atoi(item)
		m.images.askName(m, m.make.macs[i])
	}
	return nil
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
		m.quits = m.quits || !yes // the answers are "Stop the job" and "Stop and quit"
		return m.leave(true)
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
	case "for":
		m.dialog.Remove(d.ID())
		m.setFor(text)
		return m.save()
	}
	m.dialog.Remove(d.ID())
	if d.ID() == "build" {
		return m.begin(m.o.Images.Build(text, m.images.buildFor), pageImages)
	}
	if im := m.images.current(); im != nil {
		return m.begin(m.o.Images.Delete(*im), pageImages)
	}
	return nil
}

// askModel asks for a Mac's Model Identifier in the dialog ID.
func (m *UI) askModel(id, value string) {
	m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: id, Title: "Which Mac is it?", Label: "Model Identifier", Verb: "choose this Mac",
		Text: []string{"On the other Mac: " + whereModel},
		Problem: func(v string) string {
			if !modelID(v) {
				return "Type it as System Report shows it, for example MacBookAir5,2"
			}
			return ""
		}}, value, "MacBookAir5,2"))
}

// save keeps what Configure sets for next time.
func (m *UI) save() tea.Cmd {
	m.o.Theme = m.look.theme
	m.configure.refresh(m)
	if m.o.Save == nil {
		return nil
	}
	motion, mouse, save := m.look.motion, m.mouse, m.o.Save
	p := Prefs{Theme: m.look.theme.ID, Motion: &motion, Mouse: &mouse, Mac: m.o.For}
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
