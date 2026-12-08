package tui

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2/list"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// rooms is where the parts of a job are, from the page's size: the downloads, what is said about the chosen thing, and the
// stack. A height of 0 is a part that is not there.
type rooms struct {
	head                int // rows over them
	files, about, stack int
	panel               bool // the downloads and the words are in panels
}

// rooms divides H rows. Where not everything fits, the cursor's side is there.
func (r *run) rooms(lay layout, h, get int, inStack bool) rooms {
	z := rooms{head: 4}
	h -= z.head
	n := len(r.board.Layers())
	const words = 7 // what a thing is and its facts; a panel's title and edges are four more
	files := 0
	if get > 0 {
		files = get + 1
	}
	if lay.right > 0 {
		z.panel = true
		if z.stack, _ = stackH(n, h); z.stack < 12 {
			z.stack = min(h, 12)
		}
		z.files = min(files+2, z.stack-words-4)
		z.about = z.stack - z.files - 1
		if files == 0 || z.files < 4 {
			z.files, z.about = 0, z.stack
		}
		return z
	}
	if rest := h - (files + 2 + 1) - (words + 4 + 1); rest >= n { // all of them, in panels
		z.panel, z.files, z.about = true, files+2, words+4
		z.stack, _ = stackH(n, min(rest, 3*n))
		z.about = min(h-z.files-z.stack-2, 24)
		return z
	}
	if rest := h - (files + 1) - (words + 1); rest >= n {
		z.files, z.about = files, words
		z.stack, _ = stackH(n, rest)
		return z
	}
	if inStack || files == 0 {
		z.stack, _ = stackH(n, n)
		z.about = h - z.stack - 1
		return z
	}
	z.files = min(files, h-4)
	z.about = h - z.files - 1
	return z
}

// parts are what the job shows now, and where.
func (r *run) parts(lay layout, h int) (get []entry, layers []work.LayerView, inStack bool, z rooms) {
	get, layers = files(&r.board), r.board.Layers()
	inStack = r.inStack(get)
	return get, layers, inStack, r.rooms(lay, h, len(get), inStack)
}

// view is the job in the page's region, H rows high: how far it is, the downloads, what the chosen thing is, and the installer as
// it grows.
func (r *run) view(m *UI, h int) []string {
	l, lay := &m.look, m.lay
	if r.showLog {
		return r.log.view(l, "Log", lay.w, h)
	}
	get, layers, inStack, z := r.parts(lay, h)
	spin := m.spin.View()
	out := []string{spread(r.heading(l), l.s.Muted.Render(r.time(m)), lay.w), ""}
	if r.done && lay.right == 0 { // one column: how it ended, and the installer as far as it is
		out = append(out, r.ending(l, lay.w)...)
		return append(append(out, ""), r.stack.render(l, layers, lay.w, min(h-len(out)-1, 3*len(layers)), -1, spin, m.clock)...)
	}
	if r.done {
		title, on := "", surface(l)
		words := r.ending(on, lay.left-4)
		if r.err == nil && len(r.task.Done.Next) > 0 {
			title, words = "Next", append([]string{""}, words...)
		}
		rows, _ := stackH(len(layers), h-len(out))
		return append(out, beside(lay, l.s.Panel(title, "", words, lay.left, 0), r.stack.render(l, layers, lay.right, rows, -1, spin, m.clock), h)...)
	}
	out = append(out, gauge(l, lay.w, r.board.Fraction()), "")
	on, w := l, lay.left
	if z.panel {
		on, w = surface(l), lay.left-4
	}

	var left []string
	if z.files > 0 {
		rows, _ := fileRows(on, get, r.file(get), w, z.fileRows(), !inStack && !m.inMenu, spin, m.clock)
		if z.panel {
			rows = l.s.Panel("", "", rows, lay.left, z.files)
		}
		left = append(left, rows...)
	}

	title, source, words := "", work.Tools, []string(nil)
	switch {
	case inStack && len(layers) > 0:
		v := layers[r.layer(layers)]
		title, source, words = v.Name, v.Source, aboutLayer(on, &r.board, v, w, z.words(), spin, m.clock)
	case len(get) > 0:
		e := get[r.file(get)]
		title, source, words = e.name, sourceOf(e.steps[0]), aboutFile(on, e, layers, w)
	}
	switch {
	case z.panel && title == "":
		words = l.s.Panel("", "", words, lay.left, z.about)
	case z.panel:
		meta := ink(on, origin(l, int(source))).Render(l.s.Glyphs.Swatch) + on.s.Muted.Render(" "+sentence(source.String()))
		words = l.s.Panel(title, meta, append([]string{""}, words...), lay.left, z.about)
	default:
		words = fit(words, w, max(z.about, 0), "")
	}
	if len(left) > 0 {
		left = append(left, "")
	}
	left = append(left, words...)

	at := -1
	if inStack && !m.inMenu {
		at = r.layer(layers)
	}
	if lay.right > 0 {
		return append(out, beside(lay, left, r.stack.render(l, layers, lay.right, z.stack, at, spin, m.clock), h)...)
	}
	if bricks := r.stack.render(l, layers, lay.w, z.stack, at, spin, m.clock); len(bricks) > 0 {
		if z.files == 0 { // the stack takes the place of the downloads
			return append(append(append(out, bricks...), ""), left...)
		}
		left = append(append(left, ""), bricks...)
	}
	return append(out, left...)
}

// fileRows and words are the rows inside the two.
func (z rooms) fileRows() int {
	if z.panel {
		return z.files - 2
	}
	return z.files
}

func (z rooms) words() int {
	if z.panel {
		return z.about - 4
	}
	return z.about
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

// time is how long the job has run and has left.
func (r *run) time(m *UI) string {
	b := &r.board
	ran := span(m.clock.Sub(b.Began))
	switch {
	case r.done:
		return span(b.At.Sub(b.Began))
	case b.Idle() && r.failed():
		return "waiting for you"
	case b.Idle():
		return "paused"
	}
	if t := left(b, m.clock); t != "" {
		return ran + "   " + t
	}
	return ran
}

// failed reports a step that waits to be tried again.
func (r *run) failed() bool {
	for _, v := range r.board.Steps("") {
		if v.State == work.Failed {
			return true
		}
	}
	return false
}

// ending is the words once the job has ended: what was made and what to do next, or why it stopped.
func (r *run) ending(l *look, w int) []string {
	s := l.s
	w = min(w, prose)
	var out []string
	say := func(text string) { out = append(out, para(text, w, s.Base)...) }
	if r.err == nil {
		out = append(out, steps(l, r.task.Done.Next, w)...)
		if len(out) > 0 && len(r.task.Done.Facts) > 0 {
			out = append(out, "")
		}
		return append(out, rows(s, r.task.Done.Facts, w)...)
	}
	if r.stopped() {
		if f := r.task.Leaves; f != nil {
			say(f(&r.board))
		}
		return out
	}
	st := stopOf(r.err)
	if st.Why != "" {
		say(sentence(st.Why) + ".")
	}
	if st.Left != "" {
		say("Now: " + st.Left + ".")
	}
	if len(st.Do) > 0 {
		out = append(append(out, ""), steps(l, st.Do, w)...)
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
	if in == 0 {
		return strings.Split(l.s.Base.Render(items[0].(string)), "\n")
	}
	li := list.New(items...).ItemStyle(l.s.Base).EnumeratorStyle(l.s.Focus.PaddingRight(1)).Enumerator(list.Arabic)
	return strings.Split(li.String(), "\n")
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
