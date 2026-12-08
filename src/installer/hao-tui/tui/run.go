package tui

import (
	"cmp"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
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
	log     logView
	showLog bool
	done    bool
	err     error
}

func (r *run) running() bool { return r != nil && !r.done }

// uncounted reports a running layer without a byte count: it gets the spinner and the elapsed time.
func (r *run) uncounted() bool {
	for _, l := range r.board.Layers() {
		counted := false
		for _, s := range l.Running {
			counted = counted || s.Counted()
		}
		if len(l.Running) > 0 && !counted {
			return true
		}
	}
	return false
}

// stopped reports a job that ended because it was asked to.
func (r *run) stopped() bool { return r.done && errors.Is(r.err, work.ErrStopped) }

// begin starts T on page P. There is one job at a time.
func (m *UI) begin(t Task, p page) tea.Cmd {
	if m.run.running() {
		m.notice = m.run.task.Plan.Title + " is still running. Stop it first, or wait for it."
		return nil
	}
	m.runs++
	r := &run{id: m.runs, page: p, task: t}
	m.clock = m.o.Now()
	r.board.Apply(work.Began{Plan: t.Plan, At: m.clock}) // there is a stack to draw before the first delivery
	r.stack.set(r.board.Layers(), false)
	r.job = work.Begin(m.ctx, t.Plan, t.Work)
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
		if text, at, level, ok := line(&r.board, e); ok {
			r.log.add(at, level, text)
		}
		switch e.(type) {
		case work.Start, work.End, work.Finished: // the job goes on: the password was accepted
			if p, ok := m.dialog.Get(dialog.PasswordID).(*dialog.Password); ok && p.Checking() {
				m.dialog.Remove(dialog.PasswordID)
			}
		}
	}
	r.stack.set(r.board.Layers(), m.look.motion)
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
	r.stack.set(r.board.Layers(), false)
	m.outcome = Outcome{Ran: true, Stopped: r.stopped(), Err: msg.err, Result: r.task.Done}
	for _, id := range []string{"leave", "ask", dialog.PasswordID} {
		m.dialog.Remove(id)
	}
	m.yesno = nil
	if m.leaving {
		return tea.Quit
	}
	return nil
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
	gone := a.Gone()
	if gone == nil {
		return nil
	}
	return func() tea.Msg { <-gone; return askGoneMsg{a} }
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
	d := &dialog.Confirm{Name: "leave", Title: "Stop and quit?", Text: m.leaveText(), Yes: "Stop and quit", No: "Keep going", Danger: true}
	if !quits {
		d.Title, d.Yes = "Stop now?", "Stop"
	}
	m.dialog.Push(d)
}

func (m *UI) leaveText() []string {
	text := []string{m.run.task.Plan.Title + " is not finished."}
	if f := m.run.task.Leaves; f != nil {
		text = append(text, f(&m.run.board))
	}
	return text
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
	switch k.String() {
	case "l":
		r.showLog = !r.showLog
		return nil
	case "x":
		if r.running() {
			m.askLeave(false)
		}
		return nil
	case "esc":
		if r.showLog {
			r.showLog = false
			return nil
		}
		fallthrough
	case "enter":
		if r.running() || r.showLog {
			return nil
		}
		return m.putAway()
	}
	if r.showLog {
		r.log.key(k, m.lay.h-2)
	}
	return nil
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

// view is the job in W by H cells: its title, the stack, and the words beside or under it.
func (r *run) view(m *UI, w, h int) []string {
	l := &m.look
	if r.showLog {
		return r.log.view(l, r.task.Plan.Title, w, h)
	}
	title, words := r.heading(l), []string(nil)
	if r.done {
		words = r.ending(l, min(w, 76))
	}
	layers := r.board.Layers()
	const under = 6 // rows kept for the words under the stack
	z := sizeStack(len(layers), w, h-2)
	if z.beside == 0 {
		z = sizeStack(len(layers), w, h-3-under)
		z.beside = 0
	}
	if z.beside > 0 && r.done {
		words = r.ending(l, z.beside)
	}
	head := []string{title, ""}
	if z.beside > 0 {
		if r.done {
			row := z.height(len(layers))
			rows := r.stack.render(l, layers, z, "", func(v work.LayerView) []string {
				row -= z.rows // of this brick, from the end of the stack
				if (v.State != work.Failed && v.State != work.Stopped) || z.height(len(layers))-row-z.rows <= len(words) {
					return nil
				}
				return []string{stateStyle(l, v).Render(state(&r.board, v, m.clock))}
			})
			if len(words) > len(rows) {
				return append(head, words...)
			}
			return append(head, joinBeside(rows, words, markW+z.w+2)...)
		}
		return append(head, r.stack.render(l, layers, z, m.spin.View(), func(v work.LayerView) []string { return r.beside(m, v, z.beside) })...)
	}
	if !r.done {
		words = r.now(m, min(w, 76))
	}
	rows := r.stack.render(l, layers, z, m.spin.View(), func(v work.LayerView) []string {
		return []string{stateStyle(l, v).Render(state(&r.board, v, m.clock))}
	})
	if len(head)+len(rows)+1+len(words) > h { // the words matter more than the picture
		if len(head)+len(words) > h {
			head = head[:1]
		}
		return append(head, words...)
	}
	return append(append(append(head, rows...), ""), words...)
}

// heading is what the job is, or how it ended.
func (r *run) heading(l *look) string {
	g := l.s.Glyphs
	switch {
	case !r.done:
		return l.s.Title.Render(r.task.Plan.Title)
	case r.err == nil:
		return l.s.Success.Render(g.Check) + l.s.Title.Render(" "+cmp.Or(r.task.Done.Title, "Done"))
	case r.stopped():
		return l.s.Warning.Render(g.Warn) + l.s.Title.Render(" Stopped")
	}
	return l.s.Error.Render(g.Cross+" ") + l.s.Title.Render(sentence(stopOf(r.err).What))
}

// beside is the words next to a layer's brick.
func (r *run) beside(m *UI, v work.LayerView, w int) []string {
	s := m.look.s
	if len(v.Running) == 0 {
		text := state(&r.board, v, m.clock)
		if d := took(&r.board, v.ID); v.State == work.Done && d >= time.Second {
			text = "done in " + span(d)
		}
		return []string{stateStyle(&m.look, v).Render(text)}
	}
	what, how := r.words(m, v)
	if _, does, ok := strings.Cut(what, ": "); ok && ansi.StringWidth(what) > w {
		what = sentence(does) // the brick beside it says what it is for
	}
	return []string{s.Title.Render(s.Glyphs.Truncate(what, w)), s.Base.Render(how)}
}

// words are what runs in V, and how far it is.
func (r *run) words(m *UI, v work.LayerView) (what, how string) {
	st := v.Running[0]
	for _, x := range v.Running { // the one that is counted says more
		if x.Counted() {
			st = x
			break
		}
	}
	how = pace(st, m.clock)
	if t := left(&r.board, m.clock); t != "" && v.ID == r.first() {
		how += ", " + t
	}
	return doing(st), how
}

// first is the lowest layer that runs: the one that also says the time left.
func (r *run) first() work.LayerID {
	for _, l := range r.board.Layers() {
		if len(l.Running) > 0 {
			return l.ID
		}
	}
	return ""
}

// now is the words under the stack while the job runs.
func (r *run) now(m *UI, w int) []string {
	s := m.look.s
	for _, l := range r.board.Layers() {
		if len(l.Running) == 0 {
			continue
		}
		what, how := r.words(m, l)
		var out []string
		for _, t := range wrap(what, w) {
			out = append(out, s.Title.Render(t))
		}
		return append(out, s.Base.Render(how))
	}
	return []string{s.Muted.Render("Getting ready")}
}

// ending is the words once the job has ended: what was made and what to do next, or why it stopped.
func (r *run) ending(l *look, w int) []string {
	s := l.s
	var out []string
	para := func(text string) {
		for _, t := range wrap(text, w) {
			out = append(out, s.Base.Render(t))
		}
	}
	if r.err == nil {
		for _, f := range r.task.Done.Facts {
			out = append(out, s.Muted.Render(f.Label+"  ")+s.Base.Render(f.Value))
		}
		if len(out) > 0 && w < 76 {
			out = append(out, "")
		}
		return append(out, steps(l, r.task.Done.Next, w)...)
	}
	if r.stopped() {
		para("You stopped it.")
		if f := r.task.Leaves; f != nil {
			para(f(&r.board))
		}
		return out
	}
	st := stopOf(r.err)
	if st.Why != "" {
		para(sentence(st.Why) + ".")
	}
	if st.Left != "" {
		para("Now: " + st.Left + ".")
	}
	if len(st.Do) > 0 {
		if w < 76 { // beside the stack there is room
			out = append(out, "")
		}
		out = append(out, s.Title.Render("What to do"))
		out = append(out, steps(l, st.Do, w)...)
	}
	return out
}

// steps are numbered lines, each wrapped under itself.
func steps(l *look, texts []string, w int) []string {
	var out []string
	for i, t := range texts {
		n := string(rune('1'+i)) + ". "
		if len(texts) == 1 {
			n = ""
		}
		if !strings.HasSuffix(t, ".") {
			t += "."
		}
		for j, row := range wrap(sentence(t), w-len(n)) {
			if j > 0 {
				n = strings.Repeat(" ", len(n))
			}
			out = append(out, l.s.Key.Render(n)+l.s.Base.Render(row))
		}
	}
	return out
}

// stopOf is ERR in a person's words, whoever made it.
func stopOf(err error) *work.Stop {
	var st *work.Stop
	if errors.As(err, &st) {
		return st
	}
	text, _, _ := strings.Cut(err.Error(), "\n")
	return &work.Stop{What: "hao could not finish", Why: text, Do: []string{"press l to read the log", "make a report from the command list (ctrl+k) and send it to us"}, Err: err}
}
