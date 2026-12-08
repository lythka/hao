package tui

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2/list"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// prose is the widest a paragraph is set.
const prose = 72

// view is the job in the page's region H rows high: what happens at the left and the installer at the right, or in a narrow
// window the installer under the words.
func (r *run) view(m *UI, h int) []string {
	l, lay := &m.look, m.lay
	if r.showLog {
		return r.log.view(l, r.task.Plan.Title, lay.w, h)
	}
	layers := r.board.Layers()
	draw := func(w, h int) []string {
		return r.stack.render(l, layers, sizeStack(len(layers), w, h), m.spin.View(), much(&r.board, m.clock))
	}
	if lay.right > 0 {
		right := draw(lay.right, h)
		return beside(lay, r.words(m, lay.left, max(len(right), min(h, 20)), work.DownloadsAtOnce), right)
	}
	words := r.words(m, lay.w, 0, 1+max(0, h-18)/8) // a second step where there is room for it
	under := draw(lay.w, h-len(words)-1)
	if len(words)+1+len(under) > h { // the words matter more than the picture
		return words
	}
	return append(append(words, ""), under...)
}

// words are what happens, or how it ended: at most N running steps, and what is finished in the rest of H rows.
func (r *run) words(m *UI, w, h, n int) []string {
	l := &m.look
	out := []string{r.heading(l), ""}
	if r.done {
		return append(out, r.ending(l, min(w, prose))...)
	}
	out = append(out, r.now(m, w, n)...)
	if rest := h - len(out) - 3; rest >= 2 {
		if did := r.log.newest(l, rest, w); len(did) > 0 {
			out = append(append(out, "", l.s.Muted.Render("Finished")), did...)
		}
	}
	return out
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

// now is what runs at this moment, at most N steps: each its name, its bar in its source's colour, and how far it is.
func (r *run) now(m *UI, w, n int) []string {
	l := &m.look
	s := l.s
	var out []string
	for _, v := range r.board.Layers() {
		for _, st := range v.Running {
			if n--; n < 0 {
				return out
			}
			if out != nil {
				out = append(out, "")
			}
			name, does := st.Name, cmp.Or(st.Phase, st.Doing, "working")
			if !st.ID.IsDownload() && st.Item != "" && st.Item != st.Name {
				does += " (" + st.Item + ")"
			}
			how := sentence(does) + ", " + pace(st, m.clock)
			if !st.Counted() {
				out = append(out, m.spin.View()+" "+s.Title.Render(s.Glyphs.Truncate(name, w-2)), s.Base.Render(s.Glyphs.Truncate(how, w)))
				continue
			}
			out = append(out, s.Title.Render(s.Glyphs.Truncate(name, w)), bar(l, w, st.Fraction, source(l, sourceIndex(v.Source))))
			for _, t := range wrap(how, w) {
				out = append(out, s.Base.Render(t))
			}
		}
	}
	if out == nil {
		return []string{s.Muted.Render("Getting ready")}
	}
	return out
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
		out = append(out, steps(l, r.task.Done.Next, w)...)
		if len(out) > 0 && len(r.task.Done.Facts) > 0 {
			out = append(out, "")
		}
		return append(out, rows(s, r.task.Done.Facts, w)...)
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
		out = append(append(out, "", s.Title.Render("What to do")), steps(l, st.Do, w)...)
	}
	return out
}

// text is the failure as a person would send it: what the c key copies.
func (r *run) text() string {
	var b strings.Builder
	for _, t := range (Outcome{Ran: true, Err: r.err}).Card() {
		fmt.Fprintln(&b, t)
	}
	for _, e := range r.log.lines[max(0, len(r.log.lines)-20):] {
		fmt.Fprintln(&b, e.at.Format("15:04:05"), e.text)
	}
	return b.String()
}

// steps are things to do in order: a Lip Gloss list, numbered when there are several, each wrapped under itself.
func steps(l *look, texts []string, w int) []string {
	if len(texts) == 0 {
		return nil
	}
	items, in := make([]any, len(texts)), 3
	if len(texts) == 1 {
		in = 0
	}
	for i, t := range texts {
		items[i] = strings.Join(wrap(sentence(strings.TrimSuffix(t, "."))+".", w-in), "\n")
	}
	li := list.New(items...).ItemStyle(l.s.Base).EnumeratorStyle(l.s.Key.PaddingRight(1)).Enumerator(list.Arabic)
	if in == 0 {
		return strings.Split(l.s.Base.Render(items[0].(string)), "\n")
	}
	return strings.Split(li.String(), "\n")
}

// rows are labels and values: a Lip Gloss table without lines, as wide as it needs to be.
func rows(s style.Styles, facts []engine.Row, w int) []string {
	out, label, value := make([][]string, len(facts)), 0, 0
	for i, f := range facts {
		out[i] = []string{f.Label, sentence(f.Value)}
		label, value = max(label, ansi.StringWidth(f.Label)+3), max(value, ansi.StringWidth(f.Value))
	}
	return style.Grid(out, min(w, label+value), s.Muted.PaddingRight(3), s.Base)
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
