package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// entry is one thing the job does, as a person sees it: a step, or the downloads that are one thing (Python and its packages).
type entry struct {
	name  string
	steps []work.StepView
}

// entries are STEPS with downloads of one name together, the largest download first, as they are begun; then the others.
func entries(steps []work.StepView) []entry {
	var get, rest []entry
	for _, v := range steps {
		if !v.ID.IsDownload() {
			rest = append(rest, entry{v.Name, []work.StepView{v}})
		} else if i := slices.IndexFunc(get, func(e entry) bool { return e.name == v.Name }); i >= 0 {
			get[i].steps = append(get[i].steps, v)
		} else {
			get = append(get, entry{v.Name, []work.StepView{v}})
		}
	}
	slices.SortStableFunc(get, func(a, b entry) int {
		_, x := a.bytes()
		_, y := b.bytes()
		return cmp.Compare(y, x)
	})
	return append(get, rest...)
}

// files are the job's downloads.
func files(b *work.Board) []entry {
	return entries(slices.DeleteFunc(b.Steps(""), func(v work.StepView) bool { return !v.ID.IsDownload() }))
}

func (e entry) download() bool { return e.steps[0].ID.IsDownload() }

// state is the one that matters most of the entry's steps.
func (e entry) state() work.State {
	order := []work.State{work.Failed, work.Stopped, work.Running, work.Paused, work.Waiting, work.Done, work.Kept}
	best := len(order) - 1
	for _, v := range e.steps {
		best = min(best, slices.Index(order, v.State))
	}
	return order[best]
}

// bytes are what is there of the entry and what it has in all; 0 when nothing counts them.
func (e entry) bytes() (done, total int64) {
	for _, v := range e.steps {
		size := cmp.Or(v.Size, v.Total)
		total += size
		if v.State.OK() || v.Phase == checking {
			done += size
		} else {
			done += min(v.Done, size)
		}
	}
	return done, total
}

// checking is the phase in which a download that has arrived is compared with the release.
const checking = "checking"

// checks reports an entry that has arrived and is compared; its bar is then that of the check.
func (e entry) checks() bool {
	return len(e.steps) == 1 && e.steps[0].State == work.Running && e.steps[0].Phase == checking
}

func (e entry) fraction() float64 {
	done, total := e.bytes()
	if e.checks() {
		done, total = e.steps[0].Done, e.steps[0].Total
	}
	if total == 0 {
		return 0
	}
	return float64(done) / float64(total)
}

func (e entry) rate() (r float64) {
	for _, v := range e.steps {
		if v.State == work.Running {
			r += v.Rate
		}
	}
	return r
}

// counted reports an entry with a real fraction to show.
func (e entry) counted() bool {
	_, total := e.bytes()
	return total > 0 && (e.download() || counted(e.steps))
}

// failure is why one of its steps failed, or nil.
func (e entry) failure() *work.Stop {
	for _, v := range e.steps {
		if v.State == work.Failed && v.Err != nil {
			return stopOf(v.Err)
		}
	}
	return nil
}

// ids are the entry's downloads that can be steered now: those that have not ended.
func (e entry) ids() (out []work.StepID) {
	for _, v := range e.steps {
		if e.download() && (!v.State.Ended() || v.State == work.Failed) {
			out = append(out, v.ID)
		}
	}
	return out
}

// verb is what the space key does to the entry, or "".
func (e entry) verb() string {
	if len(e.ids()) == 0 {
		return ""
	}
	switch e.state() {
	case work.Failed:
		return "try again"
	case work.Paused:
		return "resume"
	}
	return "pause"
}

// cursor is what the person looks at: a download, or a layer of the stack. Until they move it, it goes with the work.
type cursor struct {
	moved bool
	layer bool // it is in the stack
	id    string
}

// find is where the cursor is in IDS, or the first that matters most of their STATES.
func (c cursor) find(layer bool, ids []string, states []work.State) int {
	if c.moved && c.layer == layer {
		if i := slices.Index(ids, c.id); i >= 0 {
			return i
		}
	}
	for _, s := range []work.State{work.Failed, work.Stopped, work.Running, work.Paused, work.Waiting} {
		if i := slices.Index(states, s); i >= 0 {
			return i
		}
	}
	return max(0, len(ids)-1)
}

// inStack reports a cursor in the stack: the person's choice, or that every download is there.
func (r *run) inStack(get []entry) bool {
	if r.at.moved {
		return r.at.layer
	}
	for _, e := range get {
		if !e.state().OK() {
			return false
		}
	}
	return true
}

func (r *run) file(get []entry) int {
	ids, states := make([]string, len(get)), make([]work.State, len(get))
	for i, e := range get {
		ids[i], states[i] = string(e.steps[0].ID), e.state()
	}
	return r.at.find(false, ids, states)
}

func (r *run) layer(layers []work.LayerView) int {
	ids, states := make([]string, len(layers)), make([]work.State, len(layers))
	for i, v := range layers {
		ids[i], states[i] = string(v.ID), v.State
	}
	return r.at.find(true, ids, states)
}

// toFile and toLayer put the cursor somewhere.
func (r *run) toFile(get []entry, i int) {
	if len(get) > 0 {
		r.at = cursor{true, false, string(get[max(0, min(len(get)-1, i))].steps[0].ID)}
	}
}

func (r *run) toLayer(layers []work.LayerView, i int) {
	if len(layers) > 0 {
		r.at = cursor{true, true, string(layers[max(0, min(len(layers)-1, i))].ID)}
	}
}

// move moves the cursor by BY rows down the screen: the stack's first layer is at its bottom.
func (r *run) move(by int) {
	get, layers := files(&r.board), r.board.Layers()
	if r.inStack(get) {
		r.toLayer(layers, r.layer(layers)-by)
		return
	}
	r.toFile(get, r.file(get)+by)
}

// cross moves the cursor to the stack, or back to the downloads. It reports false when it is there already.
func (r *run) cross(stack bool) bool {
	get, layers := files(&r.board), r.board.Layers()
	if r.inStack(get) == stack || !stack && len(get) == 0 {
		return false
	}
	r.at = cursor{}
	if stack {
		r.toLayer(layers, r.layer(layers))
	} else {
		r.toFile(get, r.file(get))
	}
	return true
}

// fileRows are the downloads in W by H cells under their heading, and which one each row is (-1: none).
func fileRows(l *look, get []entry, at, w, h int, choose bool, spin string, now time.Time) (out []string, of []int) {
	var done, total int64
	var rate float64
	for _, e := range get {
		d, t := e.bytes()
		done, total, rate = done+d, total+t, rate+e.rate()
	}
	how := amount(done, total)
	switch {
	case done == total:
		how = engine.HumanSize(total)
	case rate >= 1e3:
		how += "   " + speed(rate)
	}
	out, of = []string{spread(l.s.Title.Render("Downloads"), l.s.Base.Render(how), w)}, []int{-1}
	h--
	from := max(0, min(at-h/2, len(get)-h))
	for i := from; i < min(len(get), from+h); i++ {
		out, of = append(out, get[i].row(l, w, choose && i == at, spin, now)), append(of, i)
	}
	return out, of
}

func speed(r float64) string { return engine.HumanSize(int64(r)) + "/s" }

// row is an entry in W cells: its mark, name and bar, how much of it is there, and what happens to it.
func (e entry) row(l *look, w int, chosen bool, spin string, now time.Time) string {
	s, g, st := l.s, l.s.Glyphs, e.state()
	const marks, pct, much, last = 4, 5, 17, 12
	focus, name := " ", s.Base
	switch {
	case chosen:
		focus, name = s.Focus.Render(g.Focus), s.Title
	case st == work.Waiting:
		name = s.Muted
	}
	out := focus + " " + stateMark(l, st, e.counted(), spin) + " "

	done, total := e.bytes()
	size, bar := "", e.counted() && (st == work.Running || st == work.Paused || st == work.Failed)
	if bar && !e.checks() {
		size = amount(done, total)
	} else if total > 0 {
		size = engine.HumanSize(total)
	}
	how, as := "", s.Muted
	switch st {
	case work.Running:
		switch r := e.rate(); {
		case e.checks():
			how = checking
		case !e.counted():
			how = span(now.Sub(e.steps[0].Start))
		case r >= 1e3:
			how = speed(r)
		}
	case work.Paused:
		how, as = "paused", s.Warning
	case work.Failed:
		how, as = "failed", s.Error
	case work.Stopped:
		how, as = "stopped", s.Warning
	case work.Kept:
		how = "was here"
	case work.Done:
		if d := e.steps[0].End.Sub(e.steps[0].Start); !e.download() && d >= time.Second {
			how = span(d)
		}
	}
	room := w - marks - last
	if size != "" && room >= much+22 {
		room -= much
		as := s.Muted
		if st == work.Running {
			as = s.Base
		}
		size = as.Render(cell(g, size, much, true))
	} else {
		size = ""
	}
	nameW, mid := room, ""
	if n := min(36, max(18, w*3/10)); bar && room-n-pct-1 >= 4 {
		nameW = n
		mid = " " + thin(l, room-n-pct-1, e.fraction(), origin(l, int(sourceOf(e.steps[0])))) + s.Base.Render(cell(g, percent(e.fraction()), pct, true))
	}
	return out + name.Render(cell(g, e.name, nameW, false)) + mid + size + as.Render(cell(g, how, last, true))
}

// sourceOf is where a step's part comes from. Python and ipsw are in a layer of Apple's and are no part of macOS.
func sourceOf(v work.StepView) work.Source {
	if v.ID.IsDownload() && v.Layer == work.LayerRecovery {
		return work.Tools
	}
	return v.Source
}

// aboutFile says what a download is, where it comes from and what it becomes, or what went wrong with it.
func aboutFile(l *look, e entry, layers []work.LayerView, w int) []string {
	v := e.steps[0]
	out := para(v.About, w, l.s.Base)
	if f := e.failure(); f != nil {
		out = append(append(out, ""), para(l.s.Glyphs.Cross+" "+sentence(cmp.Or(f.Why, f.What))+".", w, l.s.Error)...)
		if f.Left != "" {
			out = append(out, para(sentence(f.Left)+".", w, l.s.Base)...)
		}
		return out
	}
	facts := []engine.Row{{Label: "File", Value: v.File}}
	if n := len(e.steps); n > 1 {
		facts[0].Value = fmt.Sprintf("%d files", n)
	}
	if v.From != "" {
		facts = append(facts, engine.Row{Label: "From", Value: v.From})
	}
	if i := slices.IndexFunc(layers, func(x work.LayerView) bool { return x.ID == v.Layer }); i >= 0 && sourceOf(v) != work.Tools {
		facts = append(facts, engine.Row{Label: "Part of", Value: layers[i].Name})
	}
	return append(append(out, ""), rows(l.s, facts, w)...)
}

// aboutLayer says what a layer is, and how far each of its steps is.
func aboutLayer(l *look, b *work.Board, v work.LayerView, w, h int, spin string, now time.Time) []string {
	var out []string
	if v.About != "" {
		out = append(para(v.About, w, l.s.Base), "")
	}
	es := entries(b.Steps(v.ID))
	at := max(0, slices.IndexFunc(es, func(e entry) bool { return !e.state().OK() }))
	h = max(1, h-len(out))
	from := max(0, min(at-h/2, len(es)-h))
	for _, e := range es[from:min(len(es), from+h)] {
		out = append(out, strings.TrimPrefix(e.row(l, w+2, false, spin, now), "  "))
	}
	return out
}

// para is TEXT in ST, as wide as a paragraph is set.
func para(text string, w int, st lipgloss.Style) (out []string) {
	for _, t := range wrap(text, min(w, prose)) {
		out = append(out, st.Render(t))
	}
	return out
}

// rows are labels and values: a Lip Gloss table without lines, as wide as it needs to be.
func rows(s style.Styles, facts []engine.Row, w int) []string {
	out, label, value := make([][]string, len(facts)), 0, 0
	for i, f := range facts {
		out[i] = []string{f.Label, sentence(f.Value)}
		label, value = max(label, ansi.StringWidth(f.Label)+3), max(value, ansi.StringWidth(f.Value))
	}
	return style.Grid(out, min(w, label+value), s.Muted.Width(label), s.Base)
}
