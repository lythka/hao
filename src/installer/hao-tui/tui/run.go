package tui

import (
	"cmp"
	"errors"
	"slices"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// run is the app's one job on the screen. It stays, ended, until the person puts it away.
type run struct {
	id      int
	page    page
	task    Task
	job     *work.Job
	board   work.Board
	stack   stack
	at      cursor
	part    int  // the chosen part of the chosen layer, -1 for none
	pick    pick // the person's view of the stack
	build   int  // the step of Build it
	details bool // the chosen download's file and server are shown
	opened  bool // the finished downloads are shown one by one
	log     logView
	showLog bool
	done    bool
	err     error
}

func (r *run) running() bool { return r != nil && !r.done }

// stopped reports a job that ended because it was asked to.
func (r *run) stopped() bool { return r.done && errors.Is(r.err, work.ErrStopped) }

// begin starts T on page P. There is one job at a time.
func (m *UI) begin(t Task, p page) tea.Cmd {
	if m.run.running() {
		m.notice = m.run.task.Plan.Title + " is still running. Stop it first, or wait for it."
		return nil
	}
	m.runs++
	r := &run{id: m.runs, page: p, task: t, part: -1}
	m.clock = m.o.Now()
	r.board.Apply(work.Began{Plan: t.Plan, At: m.clock}) // there is a stack to draw before the first delivery
	r.settle(false)
	r.job = work.Begin(m.ctx, t.Plan, t.Work, work.Attended)
	m.run = r
	return tea.Batch(m.open(p), r.next())
}

// next waits for the job's next events. After the last one it waits for the job itself.
func (r *run) next() tea.Cmd {
	job, id := r.job, r.id
	if job == nil {
		return nil
	}
	return func() tea.Msg {
		batch, ok := <-job.Events()
		if !ok {
			return endedMsg{id, job.Wait()}
		}
		return eventsMsg{id, batch}
	}
}

func (m *UI) events(msg eventsMsg) tea.Cmd {
	r := m.run
	if r == nil || msg.run != r.id {
		return nil
	}
	m.clock = m.o.Now()
	cmds := []tea.Cmd{r.next()}
	for _, e := range msg.batch {
		if a, ok := e.(*work.Ask); ok {
			cmds = append(cmds, m.ask(a))
			continue
		}
		r.board.Apply(e)
		if h, ok := e.(work.Held); ok && h.State == work.Failed {
			cmds = append(cmds, m.tell(sentence(stopOf(h.Err).What)))
		}
		if text, at, level, ok := line(&r.board, e); ok {
			r.log.add(at, level, text)
			if end, ok := e.(work.End); ok && end.State.OK() {
				r.log.lines[len(r.log.lines)-1].done = true
			}
		}
		if _, ok := e.(work.Accepted); ok {
			m.dialog.Remove(dialog.PasswordID)
		}
	}
	r.settle(m.look.motion)
	if d, ok := m.dialog.Get("leave").(*dialog.Confirm); ok { // what stopping leaves behind may have changed
		d.Text = m.leaveText()
	}
	return tea.Batch(cmds...)
}

func (m *UI) ended(msg endedMsg) tea.Cmd {
	r := m.run
	if r == nil || msg.run != r.id {
		return nil
	}
	r.done, r.err = true, msg.err
	r.board.Finished, r.board.Err = true, msg.err
	r.settle(m.look.motion)
	m.outcome = Outcome{Ran: true, Stopped: r.stopped(), Err: msg.err, Result: r.task.Done}
	for _, id := range []string{"leave", "ask", dialog.PasswordID} {
		m.dialog.Remove(id)
	}
	m.yesno = nil
	if m.leaving {
		return tea.Quit
	}
	if msg.err != nil && !r.stopped() {
		return m.tell(sentence(stopOf(msg.err).What))
	}
	return m.tell(cmp.Or(r.task.Done.Title, "Done"))
}

// tell says TEXT as a notification, when the window is behind others: an installer takes longer than anybody watches it.
func (m *UI) tell(text string) tea.Cmd {
	if m.focused {
		return nil
	}
	return tea.Raw(ansi.Notify("hao: " + text))
}

// ask opens the job's question. It goes under the question about leaving: that one was asked first.
func (m *UI) ask(a *work.Ask) tea.Cmd {
	leave := m.dialog.Get("leave")
	if a.Kind == work.AskPassword {
		if d, ok := m.dialog.Get(dialog.PasswordID).(*dialog.Password); ok {
			d.Again(a)
		} else {
			m.dialog.Push(dialog.NewPassword(a))
		}
	} else {
		m.yesno = a
		m.dialog.Push(&dialog.Confirm{Name: "ask", Title: a.Title, Text: []string{a.Text}, Yes: "Yes", No: "No"})
	}
	if leave != nil {
		m.dialog.Push(leave)
	}
	tell := m.tell(a.Title)
	gone := a.Gone()
	if gone == nil {
		return tell
	}
	return tea.Batch(tell, func() tea.Msg { <-gone; return askGoneMsg{a} })
}

// askGone closes the question A when nobody waits for its answer any more.
func (m *UI) askGone(a *work.Ask) {
	if d, ok := m.dialog.Get(dialog.PasswordID).(*dialog.Password); ok && d.Asks(a) {
		m.dialog.Remove(dialog.PasswordID)
	}
	if m.yesno == a {
		m.dialog.Remove("ask")
		m.yesno = nil
	}
}

// quit leaves the app. While a job runs it asks first.
func (m *UI) quit() tea.Cmd {
	if !m.run.running() {
		return tea.Quit
	}
	m.askLeave(true)
	return nil
}

func (m *UI) askLeave(quits bool) {
	if m.leaving {
		return
	}
	m.quits = quits
	// two ways out, the smaller one under the cursor; esc keeps the job going
	m.dialog.Push(&dialog.Confirm{Name: "leave", Title: m.run.task.Plan.Title + " is not finished", Text: m.leaveText(),
		Yes: "Stop the job", No: "Stop and quit", On: true, Actions: true, Danger: true})
}

func (m *UI) leaveText() []string {
	if f := m.run.task.Leaves; f != nil {
		return []string{f(&m.run.board)}
	}
	return []string{m.run.task.Plan.Title + " is not finished."}
}

// leave is the answer to the question about stopping.
func (m *UI) leave(yes bool) tea.Cmd {
	d, _ := m.dialog.Get("leave").(*dialog.Confirm)
	if !yes || d == nil {
		m.dialog.Remove("leave")
		return nil
	}
	m.leaving = m.leaving || m.quits
	d.Busy("Stopping. hao cleans up first; this can take up to a minute.")
	m.run.job.Stop()
	return nil // endedMsg closes the dialog, and the app when it was asked to
}

// hangup stops the job without a question: there is nobody left to ask.
func (m *UI) hangup() tea.Cmd {
	m.leaving = true
	if !m.run.running() {
		return tea.Quit
	}
	m.run.job.Stop()
	return nil
}

// runKey is a key on a page that shows the job.
func (m *UI) runKey(k tea.KeyPressMsg) tea.Cmd {
	r := m.run
	defer r.settle(m.look.motion)
	switch k.String() {
	case "l":
		r.showLog = !r.showLog
		return nil
	case "c":
		if r.done && r.err != nil {
			m.notice = "Copied what went wrong"
			return tea.SetClipboard(r.text())
		}
		return nil
	case "v":
		if can, now := r.views(); len(can) > 1 {
			r.pick.next(r.stage(), now, can)
		}
		return nil
	case "esc":
		switch {
		case r.showLog:
			r.showLog = false
		case r.details:
			r.details = false
		case r.part >= 0:
			r.part = -1
		case r.running():
			r.at, r.opened = cursor{}, false // it goes with the work again
		default:
			return m.putAway()
		}
		return nil
	}
	if r.showLog {
		r.log.key(k.String(), m.lay.h-4)
		return nil
	}
	get := files(&r.board)
	inStack := r.inStack(get)
	_, v := r.views()
	switch k.String() {
	case "enter":
		switch {
		case !inStack && !r.done && r.row(get) == rowFold || allHere(get) && !inStack && r.row(get) == rowHead:
			r.opened = !r.opened
		case r.done:
			return m.putAway()
		case !inStack:
			if _, ok := r.file(get); ok {
				r.details = !r.details
			}
		default:
			m.dialog.Push(r.reader())
		}
		return nil
	case "up", "k":
		r.move(-1)
	case "down", "j":
		r.move(1)
	case "left":
		switch {
		case v == byBuild:
			r.build = max(0, r.build-1)
		case r.part >= 0:
			r.part = -1
		default:
			r.cross(false)
		}
	case "right":
		switch {
		case v == byBuild:
			r.build = min(len(r.image().Words.Steps)-1, r.build+1)
		case inStack && r.part < 0 && len(r.parts(r.bricks())) > 0:
			r.part = 0
		default:
			r.cross(true)
		}
	case "space":
		if r.done || inStack {
			return nil
		}
		if r.row(get) == rowHead {
			ids, resume := r.all(get)
			r.steer(resume, ids)
		} else if e, ok := r.file(get); ok {
			r.steer(e.state() == work.Paused || e.state() == work.Failed, e.ids())
		}
	}
	return nil
}

// reader is everything there is to read about the chosen layer, in a dialog that scrolls.
func (r *run) reader() dialog.Dialog {
	ks := r.bricks()
	k, im := ks[r.layer(ks)], r.image()
	return &dialog.Reader{Name: "layer", Title: im.title(k.Layer), Text: func(s style.Styles, w int) []string {
		l := &look{s: s}
		_, b := layerSay(l, im, k, r.part, r.done, stripLook{}, w, "", r.board.At)
		return b.all()
	}}
}

// workKeys are the keys of a running job, the most useful first.
func (r *run) workKeys() []key.Binding {
	get := files(&r.board)
	out := []key.Binding{dialog.Key("↑↓", "choose", "up", "down")}
	switch {
	case r.inStack(get):
		if r.part < 0 && len(r.parts(r.bricks())) > 0 {
			out = append(out, dialog.Key("→", "its parts", "right"))
		}
		out = append(out, dialog.Key("enter", "all of it"))
	case r.row(get) == rowHead && !allHere(get):
		if ids, resume := r.all(get); len(ids) > 0 {
			out = append(out, dialog.Key("space", map[bool]string{true: "resume all", false: "pause all"}[resume]))
		}
	case r.row(get) == rowFold || r.row(get) == rowHead:
		out = append(out, dialog.Key("enter", map[bool]string{true: "close", false: "open"}[r.opened]))
	default:
		if e, ok := r.file(get); ok {
			if v := e.verb(); v != "" {
				out = append(out, dialog.Key("space", v))
			}
			out = append(out, dialog.Key("enter", map[bool]string{true: "less", false: "details"}[r.details]))
		}
	}
	return append(out, r.viewKeys()...)
}

// viewKeys are the keys of the stack's readings: the next one, and the steps of Build it.
func (r *run) viewKeys() []key.Binding {
	can, now := r.views()
	if len(can) < 2 {
		return nil
	}
	var out []key.Binding
	if now == byBuild {
		out = append(out, dialog.Key("←→", "step", "left", "right"))
	}
	return append(out, dialog.Key("v", can[(slices.Index(can, now)+1)%len(can)].name()))
}

// steer pauses or resumes the downloads IDS.
func (r *run) steer(resume bool, ids []work.StepID) {
	switch {
	case r.job == nil || len(ids) == 0:
	case resume:
		r.job.Resume(ids...)
	default:
		r.job.Pause(ids...)
	}
}

// all are the downloads the heading steers, and whether it lets them go on: when none of them runs or waits.
func (r *run) all(get []entry) (ids []work.StepID, resume bool) {
	resume = true
	for _, e := range get {
		ids = append(ids, e.ids()...)
		for _, v := range e.steps {
			resume = resume && v.State != work.Running && v.State != work.Waiting
		}
	}
	return ids, resume
}

// putAway goes back to the page the job was started from: the plan when it has to be tried again.
func (m *UI) putAway() tea.Cmd {
	r := m.run
	m.run = nil
	switch {
	case r.page == pageImages:
		return m.images.read(m)
	case r.page == pageNetBoot:
		return m.netboot.read(m)
	case r.installer() && r.err != nil:
		return m.make.toPlan(m)
	case r.installer():
		m.make.again(m)
		return m.make.scan(m)
	}
	return nil
}

// installer reports the Make flow's own job. The command list's jobs run on the same page.
func (r *run) installer() bool {
	return r != nil && r.page == pageMake && len(r.board.Steps(work.LayerDrive)) > 0
}
