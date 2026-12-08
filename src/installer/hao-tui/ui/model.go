// Package ui is hao create-installer's screen: three questions on a rail (Mac, drive, plan), the erase dialog,
// the progress list with its log, and the end card. It decides nothing about disks itself; package engine does.
package ui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"os/exec"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/colorprofile"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/stopwatch"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Stage is where the user is. The rail shows them in this order.
type Stage int

const (
	StageMac Stage = iota
	StageDrive
	StagePlan
	StageRun
	StageEnd
)

var stageNames = []string{"Mac", "Drive", "Plan", "Make", "Done"}

// Options are what main hands the screen.
type Options struct {
	Host    engine.Host
	Release *engine.Release
	Data    engine.Data
	ThisMac engine.ThisMac
	Cache   string // download cache, for the plan's Download row
	Minimum int64  // smallest drive, in bytes
	Runner  engine.Runner
	Styles  style.Styles
	Model   string // --model: the first question is answered
	Disk    string // /dev/diskN: the second question is answered when that drive may be erased
	Now     func() time.Time
	Tick    time.Duration // how often the elapsed time redraws during a run; 0 (tests) never
	// Embedded: the screen lives inside the hao app. Quitting before a run, and leaving the end card, send
	// LeaveMsg instead of ending the program.
	Embedded bool
	// Accessible: the erase question is huh's plain accessible prompt.
	Accessible bool
	// The hao app's composer: the plan's Image row, a panel beside the plan on wide screens, and the Mac chosen
	// here handed back so the composer follows it. All optional.
	ImageRow func() string
	Aside    func(w, h int) []string
	OnChoose func(model string)
}

// LeaveMsg asks the app to take the keys back: the installer was left before anything was erased, or finished.
type LeaveMsg struct{ Done bool }

// Model is the root model: the only owner of terminal modes and of the running job.
type Model struct {
	o      Options
	s      style.Styles
	w, h   int
	stage  Stage
	keys   keyMap
	help   bool
	choice engine.Choice

	macs   []engine.Choice
	macSel int
	macQ   *huh.Select[int] // the Mac question; it stays on screen, blurred, while the Model Identifier is typed
	other  string           // the Model Identifier, when the user picks "Another Intel Mac"
	typing bool

	drives   []engine.Drive
	driveSel int
	driveQ   *huh.Select[int] // the drives that may be erased; nil when there are none
	scanning bool
	scanGen  int
	scanErr  string

	ask *huh.Form // the open question (Mac, Model Identifier or drive): it has the keys

	plan  []engine.Row
	erase *eraseDialog

	steps    []stepState
	current  int            // the step hao is on: step.start's index, from 0
	logLines []string       // the log as charm log lines, the viewport's content
	logView  viewport.Model // the log: ↑↓ and ←→ scroll it; at its end it follows
	watch    stopwatch.Model
	spin     spinner.Model
	bar      progress.Model // the whole run
	log      *log.Logger
	cancel   context.CancelFunc
	events   chan tea.Msg
	started  time.Time

	runBar  progress.Model // the whole run, animated on its own frames
	motion  bool
	origins [4]color.Color

	end    engine.Outcome
	quitOK bool // q was pressed once during a run: the next q stops it
}

type stepState struct {
	name, note  string
	state       engine.State // Waiting, Active, OK or Fail
	done, total int64
	item        string    // what the step is on now
	began, end  time.Time // when it started and finished
	lastAt      time.Time // the last progress event, for the rate
	lastDone    int64
	rates       []float64 // units per second between progress events, newest last
}

// New builds the screen at its first question.
func New(o Options) *Model {
	if o.Now == nil {
		o.Now = time.Now
	}
	m := &Model{o: o, s: o.Styles, keys: newKeys(), logView: viewport.New()}
	m.logView.SetHorizontalStep(8)
	m.watch = stopwatch.New(stopwatch.WithInterval(time.Second))
	m.spin = spinner.New(spinner.WithSpinner(spinner.Pulse))
	m.motion = true
	m.restyle()
	m.macs = engine.MacChoices(o.Release, o.Data, o.ThisMac)
	if o.Model != "" {
		m.choice = choiceFor(m.macs, o.Model, o.Data)
		m.stage = StageDrive
	}
	return m
}

// choiceFor is the answer for --model MODEL: a proven model, or MODEL composed and not proven.
func choiceFor(macs []engine.Choice, model string, d engine.Data) engine.Choice {
	for _, c := range macs {
		if c.Model == model {
			return c
		}
	}
	return engine.Choice{Kind: "other", Model: model, Label: d.ModelName(model), Note: "composed from OCLP's model data: not proven"}
}

// End is the card printed after the program returns, and hao's exit code.
func (m *Model) End() engine.Outcome { return m.end }

// Messages.
type (
	drivesMsg struct {
		gen    int
		drives []engine.Drive
		err    error
	}
	eventMsg   engine.Ev
	runDoneMsg struct{ err error }
	authMsg    struct{ err error }
)

// Authorizer is a runner that needs the administrator password before it runs: Authorize is the command that asks
// for it (sudo -v), run with the terminal handed over; nil when nothing needs asking.
type Authorizer interface{ Authorize() *exec.Cmd }

func (m *Model) Init() tea.Cmd {
	if m.stage == StageDrive {
		return m.toDrive()
	}
	return m.askMac()
}

// askMac opens the first question: a huh select over the Macs, the cursor on the last answer.
func (m *Model) askMac() tea.Cmd {
	m.typing = false
	m.macQ = huh.NewSelect[int]().Title("Which Mac is the installer for?").
		Description("Your Mac's model: Apple menu › About This Mac › More Info › System Report").
		Options(m.macOptions()...).Value(&m.macSel)
	m.ask = m.form(m.macQ)
	return m.ask.Init()
}

// askOther asks for the Model Identifier under the Mac question, which stays on screen as answered.
func (m *Model) askOther() tea.Cmd {
	m.typing = true
	in := huh.NewInput().Title("Model Identifier").Description("For example MacBookAir5,2; esc goes back").
		Placeholder("MacBookAir5,2").CharLimit(24).Value(&m.other).
		Validate(func(v string) error {
			if strings.TrimSpace(v) == "" {
				return errors.New("type the Model Identifier, for example MacBookAir5,2")
			}
			return nil
		})
	m.ask = m.form(in)
	return m.ask.Init()
}

// toDrive opens the drive question on the drives already found and looks for drives again.
func (m *Model) toDrive() tea.Cmd {
	m.stage = StageDrive
	return tea.Batch(m.askDrive(), m.scan())
}

// askDrive offers the drives that may be erased; the refused ones are listed under it and are never options.
func (m *Model) askDrive() tea.Cmd {
	m.ask, m.driveQ = nil, nil
	if m.driveSel = firstUsable(m.drives, m.driveSel); m.driveSel < 0 {
		return nil
	}
	m.driveQ = huh.NewSelect[int]().Title("Which USB drive?").
		Description(fmt.Sprintf("At least %d GB; it is erased. This Mac's own disks are never listed.", m.o.Minimum/engine.GB)).
		Options(m.driveOptions()...).Value(&m.driveSel)
	m.ask = m.form(m.driveQ)
	return m.ask.Init()
}

// answer hands a key, or huh's own follow-up message, to the open question and moves on once huh has completed it.
func (m *Model) answer(msg tea.Msg) tea.Cmd {
	if m.ask == nil {
		return nil
	}
	f, cmd := m.ask.Update(msg)
	if m.ask = f.(*huh.Form); m.ask.State != huh.StateCompleted {
		return cmd
	}
	m.ask = nil
	switch {
	case m.stage == StageDrive:
		return m.toPlan()
	case m.typing:
		m.typing = false
		m.chose(choiceFor(m.macs, strings.TrimSpace(m.other), m.o.Data))
	case m.macs[m.macSel].Kind == "other":
		return m.askOther()
	default:
		m.chose(m.macs[m.macSel])
	}
	return m.toDrive()
}

// form is one question as a huh form in the theme's roles. No help line (the footer has the keys) and no "/" filter
// (q, r and ? are this screen's keys).
func (m *Model) form(f huh.Field) *huh.Form {
	km := huh.NewDefaultKeyMap()
	km.Select.Filter.SetEnabled(false)
	return huh.NewForm(huh.NewGroup(f)).WithTheme(m.s.Huh()).WithKeyMap(km).WithShowHelp(false).
		WithAccessible(m.o.Accessible)
}

// macOptions are the first question's answers: the Mac, and what choosing it means.
func (m *Model) macOptions() []huh.Option[int] {
	opts := make([]huh.Option[int], len(m.macs))
	for i, c := range m.macs {
		opts[i] = huh.NewOption(c.Label+"  "+m.s.Muted.Render(c.Note), i)
	}
	return opts
}

// driveOptions are the drives that may be erased, valued by their index in m.drives.
func (m *Model) driveOptions() []huh.Option[int] {
	var opts []huh.Option[int]
	for i, d := range m.drives {
		if d.Refusal == "" {
			opts = append(opts, huh.NewOption(d.Label(), i))
		}
	}
	return opts
}

func (m *Model) scan() tea.Cmd {
	m.scanning, m.scanErr = true, ""
	m.scanGen++
	gen, h, minimum := m.scanGen, m.o.Host, m.o.Minimum
	return func() tea.Msg {
		ds, err := engine.Drives(context.Background(), h, engine.External, minimum)
		return drivesMsg{gen: gen, drives: ds, err: err}
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil
	case drivesMsg:
		if msg.gen != m.scanGen {
			return m, nil // an older scan; a newer one is on its way
		}
		m.scanning = false
		if msg.err != nil {
			m.scanErr = msg.err.Error()
			return m, nil
		}
		m.drives = m.drives[:0]
		for _, d := range msg.drives {
			if !d.Own { // the screen promises this Mac's own disks are never listed, whatever diskutil says
				m.drives = append(m.drives, d)
			}
		}
		if m.stage != StageDrive {
			return m, nil // the user went back before the drives were read
		}
		cmd := m.askDrive()
		if m.o.Disk != "" {
			want := engine.Normalize(m.o.Disk)
			m.o.Disk = ""
			for i, d := range m.drives {
				if d.ID == want && d.Refusal == "" {
					m.driveSel = i
					return m, m.toPlan()
				}
			}
		}
		return m, cmd
	case eventMsg:
		m.apply(engine.Ev(msg))
		return m, tea.Batch(m.waitEvent(), m.aim())
	case authMsg:
		if msg.err != nil {
			m.stage, m.started = StageRun, m.o.Now()
			m.finish(&engine.Stop{What: "the administrator password was not given",
				Untouched: "nothing was erased, downloaded or written",
				Options:   []string{"start again and enter your password when hao asks"}})
			return m, notify(m.end.Title)
		}
		return m, m.begin()
	case runDoneMsg:
		m.finish(msg.err)
		if m.end.OK {
			return m, tea.Batch(m.aim(), notify("the USB installer is ready"))
		}
		return m, notify(m.end.Title)
	case progress.FrameMsg:
		var cmd tea.Cmd
		m.runBar, cmd = m.runBar.Update(msg)
		return m, cmd
	case spinner.TickMsg:
		if m.stage != StageRun {
			return m, nil // the spinner stops with the run
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case stopwatch.TickMsg, stopwatch.StartStopMsg, stopwatch.ResetMsg:
		var cmd tea.Cmd
		m.watch, cmd = m.watch.Update(msg)
		return m, cmd
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	if m.erase != nil { // huh finishes a submit with its own messages
		cmd := m.erase.update(msg)
		if m.erase.done() {
			m.erase = nil
			return m, m.start()
		}
		return m, cmd
	}
	return m, m.answer(msg)
}

// key routes a key once: unconditional exit, the erase dialog, the Model Identifier field, help, then the stage.
func (m *Model) key(msg tea.KeyPressMsg) tea.Cmd {
	m.syncKeys()
	if key.Matches(msg, m.keys.ForceQuit) {
		return m.quit()
	}
	if m.erase != nil {
		res, cmd := m.erase.key(msg)
		switch res {
		case eraseCancel:
			m.erase = nil
		case eraseConfirm:
			m.erase = nil
			return m.start()
		}
		return cmd
	}
	if m.typing {
		if key.Matches(msg, m.keys.Back) {
			return m.askMac()
		}
		return m.answer(msg)
	}
	if m.help {
		if key.Matches(msg, m.keys.Help, m.keys.Back) {
			m.help = false
		}
		return nil
	}
	if key.Matches(msg, m.keys.Help) {
		m.help = true
		return nil
	}
	switch m.stage {
	case StageMac, StageDrive: // the select has the moves and enter
		switch {
		case key.Matches(msg, m.keys.Quit):
			return m.quit()
		case m.stage == StageMac: // r and esc mean nothing on the first question
		case key.Matches(msg, m.keys.Rescan):
			return m.scan()
		case key.Matches(msg, m.keys.Back):
			m.stage = StageMac
			return m.askMac()
		}
		return m.answer(msg)
	case StagePlan:
		switch {
		case key.Matches(msg, m.keys.Back):
			return m.toDrive()
		case key.Matches(msg, m.keys.Erase):
			m.erase = newEraseDialog(m.drives[m.driveSel], m.s, m.o.Accessible)
			return m.erase.focus()
		case key.Matches(msg, m.keys.Quit):
			return m.quit()
		}
	case StageRun:
		switch {
		case key.Matches(msg, m.keys.Follow):
			m.logView.GotoBottom()
		case key.Matches(msg, m.keys.Quit):
			if m.quitOK {
				return m.quit()
			}
			m.quitOK = true
		default: // the log scrolls: ↑ ↓ pgup pgdn; a log not at its end is paused there
			var cmd tea.Cmd
			m.logView, cmd = m.logView.Update(msg)
			return cmd
		}
	case StageEnd:
		if key.Matches(msg, m.keys.Quit, m.keys.Choose, m.keys.Back) {
			if m.o.Embedded {
				return m.leave()
			}
			return tea.Quit
		}
	}
	return nil
}

func (m *Model) toPlan() tea.Cmd {
	m.plan = engine.Plan(m.o.Release, m.o.Data, m.choice, m.drives[m.driveSel], m.o.Cache)
	if m.o.ImageRow != nil {
		if v := m.o.ImageRow(); v != "" {
			m.plan = append(m.plan, engine.Row{Label: "Image", Value: v})
		}
	}
	m.stage = StagePlan
	return nil
}

// chose records the Mac and tells the composer.
func (m *Model) chose(c engine.Choice) {
	m.choice = c
	if m.o.OnChoose != nil && c.Model != "" {
		m.o.OnChoose(c.Model)
	}
}

// quit stops a running job safely, or leaves: ctrl+c is exit code 130 as in the Python hao.
func (m *Model) quit() tea.Cmd {
	if m.stage == StageRun && m.cancel != nil {
		m.cancel()
		return nil // runDoneMsg ends the run with a stop card
	}
	if m.o.Embedded {
		return m.leave()
	}
	if m.stage != StageEnd {
		m.end = engine.Outcome{Title: "Stopped: nothing was erased, downloaded or written", Code: 130}
	}
	return tea.Quit
}

func firstUsable(ds []engine.Drive, cur int) int {
	if cur >= 0 && cur < len(ds) && ds[cur].Refusal == "" {
		return cur
	}
	for i, d := range ds {
		if d.Refusal == "" {
			return i
		}
	}
	return -1
}

// start asks for the administrator password first when the runner needs it (the one time the terminal is handed
// over), then begins.
func (m *Model) start() tea.Cmd {
	if a, ok := m.o.Runner.(Authorizer); ok {
		if cmd := a.Authorize(); cmd != nil {
			return tea.ExecProcess(cmd, func(err error) tea.Msg { return authMsg{err} })
		}
	}
	return m.begin()
}

// begin confirms the drive is still the one the user typed, then runs the job off the update loop.
func (m *Model) begin() tea.Cmd {
	d := m.drives[m.driveSel]
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.stage, m.started, m.quitOK = StageRun, m.o.Now(), false
	m.steps, m.current = nil, 0
	m.runBar.SetPercent(0)
	for _, n := range m.o.Runner.Steps() {
		m.steps = append(m.steps, stepState{name: n})
	}
	m.events = make(chan tea.Msg, 256)
	host, runner, job := m.o.Host, m.o.Runner, engine.Job{Release: m.o.Release, Choice: m.choice, Drive: d, Minimum: m.o.Minimum}
	events := m.events
	go func() {
		id, err := engine.IdentityOf(ctx, host, d.ID)
		if err == nil {
			if why := engine.Recheck(ctx, host, d.ID, id, engine.External, job.Minimum); why != "" {
				err = &engine.Stop{What: "the drive may not be erased now: " + why, Untouched: "nothing was erased"}
			}
		}
		if err == nil {
			job.Identity = id
			err = runner.Run(ctx, job, func(e engine.Ev) { events <- eventMsg(e) })
		}
		events <- runDoneMsg{err: err}
		close(events)
	}()
	if m.o.Tick <= 0 { // tests: no clock
		return m.waitEvent()
	}
	return tea.Batch(m.waitEvent(), m.watch.Reset(), m.watch.Start(), m.spin.Tick)
}

func (m *Model) waitEvent() tea.Cmd {
	ch := m.events
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		return msg
	}
}

// apply takes one of hao's events (engine.Runner lists them) into the step it belongs to.
func (m *Model) apply(e engine.Ev) {
	if e.Name() == "step.start" {
		m.current = int(e.Int("index")) - 1
	}
	if m.current < 0 || m.current >= len(m.steps) {
		return
	}
	s := &m.steps[m.current]
	now := m.o.Now()
	switch e.Name() {
	case "step.start":
		s.state, s.began = engine.Active, now
	case "progress", "fetch.progress", "install.progress":
		done := e.Int("done")
		if !s.lastAt.IsZero() && now.After(s.lastAt) && done >= s.lastDone {
			s.rates = append(s.rates, float64(done-s.lastDone)/now.Sub(s.lastAt).Seconds())
			if len(s.rates) > 48 {
				s.rates = s.rates[len(s.rates)-48:]
			}
		}
		s.lastAt, s.lastDone = now, done
		s.done, s.total = done, e.Int("total")
	case "task.start":
		s.item = e.Str("text")
	case "item", "task.end", "stick.step", "backend.output", "note":
		m.logger().Info(logText(e), "step", s.name)
	case "warning":
		m.logger().Warn(logText(e), "step", s.name)
	case "step.end":
		if e.State() == engine.Fail {
			s.state, s.note, s.end = engine.Fail, e.Str("text"), now
			m.logger().Error(e.Str("text"), "step", s.name)
			break
		}
		s.state, s.note, s.end, s.item = engine.OK, e.Str("text"), now, ""
		m.logger().Info("done", "step", s.name, "took", now.Sub(s.began).Round(time.Second))
	}
}

func (m *Model) finish(err error) {
	if m.cancel != nil {
		m.cancel()
	}
	m.stage = StageEnd
	d := m.drives[m.driveSel]
	if err == nil {
		m.end = engine.Outcome{OK: true, Title: "The USB installer is ready", Facts: []engine.Row{
			{Label: "Release", Value: m.o.Release.Version}, {Label: "Drive", Value: d.Label()},
			{Label: "Time", Value: m.o.Now().Sub(m.started).Round(time.Second).String()},
			{Label: "Next", Value: "plug it into the " + m.choice.Label + ", hold Option while it starts and choose EFI Boot; the installer opens by itself"}}}
		return
	}
	for i := range m.steps {
		if m.steps[i].state == engine.Active {
			m.steps[i].state = engine.Fail
		}
	}
	var stop *engine.Stop
	if errors.As(err, &stop) {
		m.end = stop.Outcome()
	} else {
		m.end = engine.Outcome{Title: "Stopped: " + err.Error(), Code: 1}
	}
	if m.cancel != nil && strings.Contains(m.end.Title, "stopped at") {
		m.end.Code = 130
	}
}

// keyMap is create-installer's keys. Bubbles help renders the footer and the ? list from it; syncKeys enables the
// keys that do something where the user is (a disabled key neither matches nor shows).
type keyMap struct {
	Up, Down, Choose, Erase, Back, Rescan, Follow, Scroll, Help, Quit, ForceQuit key.Binding
}

func newKeys() keyMap {
	b := func(help, desc string, ks ...string) key.Binding {
		return key.NewBinding(key.WithKeys(ks...), key.WithHelp(help, desc))
	}
	return keyMap{
		Up: b("↑↓", "move", "up", "k"), Down: b("↓", "down", "down", "j"),
		Choose: b("enter", "choose", "enter"), Erase: b("enter", "erase and make", "enter"),
		Back: b("esc", "back", "esc"), Rescan: b("r", "look again", "r"),
		Follow: b("f", "follow log", "f"), Scroll: b("↑↓←→", "scroll log", "up", "down", "left", "right", "pgup", "pgdown"),
		Help: b("?", "keys", "?"), Quit: b("q", "quit", "q"), ForceQuit: b("ctrl+c", "stop now", "ctrl+c"),
	}
}

func (k keyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Up, k.Choose, k.Erase, k.Follow, k.Scroll, k.Rescan, k.Back, k.Quit}
}

func (k keyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{{k.Up, k.Choose, k.Erase, k.Back}, {k.Rescan, k.Follow, k.Scroll, k.Quit, k.ForceQuit}}
}

func (m *Model) syncKeys() {
	k, at := &m.keys, m.stage
	asking := m.typing || m.erase != nil
	k.Up.SetEnabled(!asking && (at == StageMac || at == StageDrive))
	k.Choose.SetEnabled(m.typing || at == StageMac || at == StageDrive || at == StageEnd)
	k.Erase.SetEnabled(at == StagePlan || m.erase != nil)
	k.Back.SetEnabled(asking || at != StageMac && at != StageRun)
	k.Rescan.SetEnabled(!asking && at == StageDrive)
	k.Follow.SetEnabled(at == StageRun)
	k.Scroll.SetEnabled(at == StageRun)
	k.Quit.SetEnabled(!asking)
	if at == StageRun {
		k.Quit.SetHelp("q q", "stop")
	} else {
		k.Quit.SetHelp("q", "quit")
	}
}

// Keys is the installer's key map as it stands, for the app's footer and ? list.
func (m *Model) Keys() keyMap { m.syncKeys(); return m.keys }

// leave hands the keys back to the app and starts the next visit at the first question (answers kept).
func (m *Model) leave() tea.Cmd {
	done := m.stage == StageEnd && m.end.OK
	if m.stage == StageEnd {
		if m.choice.Model != "" {
			m.stage = StageDrive
			m.askDrive()
		} else {
			m.stage = StageMac
			m.askMac()
		}
	}
	return func() tea.Msg { return LeaveMsg{Done: done} }
}

// SetStyles switches the theme.
func (m *Model) SetStyles(s style.Styles) { m.s, m.o.Styles = s, s; m.styleLog(); m.restyle() }

// restyle puts the spinner and the run's bar in the theme's roles.
func (m *Model) restyle() {
	t := m.s.Tokens
	m.spin.Style = m.s.Focus
	m.bar = progress.New(progress.WithColors(lipgloss.Color(t.Accent), lipgloss.Color(t.Info)))
	pct := m.runBar.Percent()
	m.runBar = progress.New(progress.WithColors(lipgloss.Color(t.Accent), lipgloss.Color(t.Info)),
		progress.WithSpringOptions(18, 1))
	m.runBar.EmptyColor = lipgloss.Color(t.Border)
	m.runBar.PercentageStyle = m.s.Base
	m.runBar.SetPercent(pct)
	m.bar.EmptyColor = lipgloss.Color(t.Border)
	m.bar.PercentageStyle = m.s.Base
}

// SetSize is the region the installer draws in.
func (m *Model) SetSize(w, h int) { m.w, m.h = w, h }

// Running reports a build in progress and its progress in percent.
func (m *Model) Running() (pct int, running bool) {
	if m.stage != StageRun {
		return 0, false
	}
	return int(m.fraction() * 100), true
}

// Typing reports whether a text field has the keys.
func (m *Model) Typing() bool { return m.typing || m.erase != nil }

// AtFirst reports whether esc has nowhere to go back to inside the installer.
func (m *Model) AtFirst() bool { return m.stage == StageMac && !m.typing && m.erase == nil && !m.help }

// Stop stops a running build safely (ctrl+c inside the app); nil when nothing runs.
func (m *Model) Stop() tea.Cmd {
	if m.stage == StageRun && m.cancel != nil {
		m.cancel()
		return func() tea.Msg { return nil }
	}
	return nil
}

// Status is the installer's state for the terminal's program status (OSC 7501): working with progress during the
// build, blocked on the erase question, then done or failed.
func (m *Model) Status() *tea.ProgramStatus {
	st := &tea.ProgramStatus{App: "hao", Title: "Make the USB installer"}
	switch {
	case m.erase != nil:
		st.State, st.Kind, st.Message = tea.ProgramStateBlocked, ansi.ProgramStatusKindPermission, "type the drive's name to erase it"
	case m.stage == StageRun:
		st.State, st.Progress, st.HasProgress = tea.ProgramStateWorking, int(m.fraction()*100), true
	case m.stage == StageEnd && m.end.OK:
		st.State, st.Message = tea.ProgramStateDone, m.end.Title
	case m.stage == StageEnd:
		st.State, st.Message = tea.ProgramStateError, m.end.Title
	default:
		return nil
	}
	return st
}

// logger is the run's log as charm log lines (time, level, message, the step), each line kept for the log pane.
func (m *Model) logger() *log.Logger {
	if m.log == nil {
		m.log = log.NewWithOptions(lineWriter{m}, log.Options{ReportTimestamp: true, TimeFormat: "15:04:05",
			TimeFunction: func(time.Time) time.Time { return m.o.Now() }})
		m.styleLog()
	}
	return m.log
}

// styleLog puts the log in the theme's roles.
func (m *Model) styleLog() {
	if m.log == nil {
		return
	}
	s := m.s
	st := log.DefaultStyles()
	st.Timestamp, st.Message, st.Key, st.Value, st.Separator = s.Muted, s.Base, s.Muted, s.Muted, s.Muted
	st.Levels[log.InfoLevel] = s.Info.Bold(true).SetString("INFO")
	st.Levels[log.ErrorLevel] = s.Error.Bold(true).SetString("FAIL")
	st.Levels[log.WarnLevel] = s.Warning.Bold(true).SetString("WARN")
	m.log.SetStyles(st)
	m.log.SetColorProfile(colorprofile.TrueColor)
	if s.NoColor {
		m.log.SetColorProfile(colorprofile.NoTTY)
	}
}

type lineWriter struct{ m *Model }

// logText is an event's own text as hao wrote it (its spacing kept), or its summary line.
func logText(e engine.Ev) string {
	if t := e.Str("text"); t != "" {
		return t
	}
	return e.Line()
}

// Write keeps each log line for the viewport, which stays at its end unless the user scrolled up.
func (w lineWriter) Write(p []byte) (int, error) {
	m := w.m
	following := m.logView.AtBottom()
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		m.logLines = append(m.logLines, l)
	}
	if n := len(m.logLines); n > 5000 {
		m.logLines = m.logLines[n-5000:]
	}
	m.logView.SetContentLines(m.logLines)
	if following {
		m.logView.GotoBottom()
	}
	return len(p), nil
}
