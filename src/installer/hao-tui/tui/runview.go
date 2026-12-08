package tui

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2/list"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The job on its page: how far the whole job is, over everything; then panels on one grid that fill the window. At the
// left the downloads, or how the job ended, and under them what the chosen thing is; at the right the stack. In one column
// they are under each other, the stack at the foot.

// place is where something that can be clicked is on the run's rows: a row of the downloads or a layer of the stack.
type place struct {
	id      string // "row:ID" or "layer:I"
	x, y, w int
}

// image is the image the job makes: the task's, or its plan's layers without words.
func (r *run) image() *Image {
	if r.task.Image != nil {
		return r.task.Image
	}
	return &Image{Layers: r.board.Plan.Layers}
}

// bricks are the image's layers now, top first.
func (r *run) bricks() []brick { return bricks(r.image(), &r.board) }

// parts are the chosen layer's parts.
func (r *run) parts(ks []brick) []engine.PartWords {
	if len(ks) == 0 {
		return nil
	}
	w, _ := r.image().words(ks[r.layer(ks)].ID)
	return w.Parts
}

// stage is where the job is in the Make flow's steps: Make, or Done once it has ended.
func (r *run) stage() stage {
	if r.done {
		return stageDone
	}
	return stageMake
}

// views are the readings the stack has now, and the one it shows.
func (r *run) views() (can []view, now view) {
	im := r.image()
	can = []view{byOrder}
	if im.sized() {
		can = []view{bySize, byOrder}
	}
	if r.done && r.err == nil && len(im.Words.Steps) > 0 {
		can = append(can, byBuild)
	}
	def := byOrder
	switch {
	case r.done && r.err == nil:
		def = bySize
	case !r.done && !allHere(files(&r.board)):
		def = bySize // while bytes arrive: what they become, to scale
	}
	return can, r.pick.of(r.stage(), def, can)
}

// allHere reports that every download is here.
func allHere(get []entry) bool {
	for _, e := range get {
		if !e.state().OK() {
			return false
		}
	}
	return true
}

// settle aims the stack at the board as it is now.
func (r *run) settle(motion bool) {
	ks := r.bricks()
	_, v := r.views()
	rail := -1
	if v == byOrder {
		rail = lit(ks)
	}
	r.stack.way = ""
	if parts := r.parts(ks); r.inStack(files(&r.board)) && r.part >= 0 && r.part < len(parts) {
		r.stack.way = parts[r.part].Key
	}
	r.stack.aim(ks, v, rail, r.build, motion)
}

// scene is the stack as the job shows it.
func (r *run) scene(m *UI) scene {
	ks := r.bricks()
	_, v := r.views()
	at := -1
	if r.inStack(files(&r.board)) && !m.inMenu {
		at = r.layer(ks)
	}
	sc := scene{im: r.image(), ks: ks, v: v, at: at, choose: true, step: r.build, spin: m.spin.View(), now: m.clock}
	if r.installer() {
		st, word := plateState(&r.board)
		d := sc.im.Drive
		sc.plate = plate{mark: stateMarkOf(&m.look, st, m.spin.View()), name: cmp.Or(d.ID, "USB drive"), rest: driveWords(d), word: word}
		if r.done && r.err == nil { // the drive goes to the Mac it is for: that Mac stands under the image
			name, line := sc.im.mac()
			sc.plate = plate{name: name, rest: line}
		}
	}
	return sc
}

// stateMarkOf is a step's state in one cell.
func stateMarkOf(l *look, st work.State, spin string) string {
	s, g := l.s, l.s.Glyphs
	switch st {
	case work.Running:
		return spin
	case work.Done, work.Kept:
		return s.Success.Render(g.Check)
	case work.Failed:
		return s.Error.Render(g.Cross)
	case work.Stopped, work.Paused:
		return s.Warning.Render(g.Warn)
	}
	return s.Muted.Render(g.Pending)
}

// view is the job in the page's region, H rows high.
func (r *run) view(m *UI, h int) []string {
	rows, _ := r.compose(m, h)
	return rows
}

// gutterCols is the canvas between the two columns.
const gutterCols = 3

// compose is the job in H rows, and the places in it that can be clicked.
func (r *run) compose(m *UI, h int) ([]string, []place) {
	l, lay := &m.look, m.lay
	if r.showLog {
		return r.log.view(l, "Log", lay.w, h), nil
	}
	if r.done && r.err == nil && r.installer() { // the bands of Done: its facts, the next steps beside the stack, the next action
		sc := r.scene(m)
		left := func(w, h int) ([]string, []place) { return r.leftPanels(m, surface(l), w, h) }
		right := func(w, h int) ([]string, []place) { return stackPanel(l, &r.stack, sc, nil, w, h) }
		return bands(l, lay.w, h, r.doneTiles(m), left, right, nextBand(l, l.s.Action.Render(" enter ")+l.s.Base.Render("  make another installer"), ""))
	}
	out := []string{spread(r.heading(l), r.time(m), lay.w)}
	if r.done {
		out = append(out, "")
	} else {
		out = append(out, gauge(l, lay.w, r.board.Fraction()), "")
	}
	body := h - len(out)
	on := surface(l)
	sc := r.scene(m)
	var places []place
	// stackPanel is the stack in a panel W by H at X, Y, and Build it's step under it.
	stackPanel := func(w, h, x, y int) []string {
		rows, ps := stackPanel(l, &r.stack, sc, nil, w, h)
		for _, p := range ps {
			places = append(places, place{p.id, x + p.x, y + p.y, p.w})
		}
		return rows
	}
	if lay.w >= pairFrom {
		ws := cols12(lay.w, 7, 5)
		left, ps := r.leftPanels(m, on, ws[0], body)
		for _, p := range ps {
			places = append(places, place{p.id, p.x, p.y + len(out), p.w})
		}
		right := stackPanel(ws[1], body, ws[0]+gridGap, len(out))
		return append(out, joinBeside(fit(left, ws[0], body, ""), right, ws[0]+gridGap)...), places
	}
	// One column: the stack at the foot takes what it needs, the panels the rest.
	stackH := narrowStack(body)
	left, ps := r.leftPanels(m, on, lay.w, body-stackH-1)
	for _, p := range ps {
		places = append(places, place{p.id, p.x, p.y + len(out), p.w})
	}
	out = append(out, fit(left, lay.w, body-stackH-1, "")...)
	out = append(out, "")
	return append(out, stackPanel(lay.w, stackH, 0, len(out))...), places
}

// leftPanels are the job's left column, W by H: the downloads or how the job ended, then what the chosen thing is.
func (r *run) leftPanels(m *UI, on *look, w, h int) ([]string, []place) {
	l := &m.look
	inner := w - 4
	get := versioned(files(&r.board), r.image())
	ks := r.bricks()
	inStack := r.inStack(get)
	var top []string
	var places []place
	switch {
	case r.done && r.err == nil:
		top = r.donePanels(m, on, w)
	case r.done:
		top = l.s.Panel("", "", r.ending(on, inner), w, 0)
	case len(get) > 0:
		z := r.listing(get)
		rows, of := downloadRows(on, z, r.row(get), inner, !inStack && !m.inMenu, m.spin.View(), m.clock)
		room := max(3, h*3/5-2)
		if h < 14 { // no room for what the chosen one is: the downloads have it all
			room = h - 2
		}
		if len(rows) > room { // the chosen row stays in sight
			at := max(0, slices.Index(of, r.row(get)))
			from := max(0, min(at-room/2, len(rows)-room))
			rows, of = rows[from:from+room], of[from:from+room]
		}
		for i, id := range of {
			if i == 0 || of[i-1] != id {
				places = append(places, place{"row:" + id, 0, 1 + i, w})
			}
		}
		top = l.s.Panel("", "", rows, w, 0)
	}
	room := h - len(top)
	if len(top) > 0 {
		room--
	}
	if room < 6 {
		return top, places
	}
	head, b := r.explain(m, on, get, ks, inStack, inner)
	lines, cut := b.fit(room - 2 - 2)
	if cut {
		lines = append(lines, "", on.s.Muted.Render("enter shows all of it"))
	}
	say := l.s.Panel("", "", append([]string{head, ""}, lines...), w, room)
	if len(top) > 0 {
		top = append(top, "")
	}
	return append(top, say...), places
}

// explain is what the panel says about the chosen thing: a layer of the stack, or a row of the downloads.
func (r *run) explain(m *UI, on *look, get []entry, ks []brick, inStack bool, w int) (string, blocks) {
	s := on.s
	im := r.image()
	if inStack || len(get) == 0 || r.done {
		if len(ks) == 0 {
			return "", nil
		}
		return layerSay(on, im, ks[r.layer(ks)], r.part, false, stripLook{r.stack.frames, m.look.motion}, w, m.spin.View(), m.clock)
	}
	z := r.listing(get)
	switch id := r.row(get); id {
	case rowHead:
		var total int64
		for _, e := range get {
			_, t := e.bytes()
			total += t
		}
		head := headline(s, "Downloads", "", s.Title.Render(size(total)), w)
		return head, blocks{para("Each file is checked against the release before it is used.", w, s.Base), downloads(on, m.make.offer.Sources, w)}
	case rowFold:
		var lines []string
		for _, e := range z.folded {
			_, t := e.bytes()
			lines = append(lines, spread(s.Success.Render(s.Glyphs.Check)+" "+s.Base.Render(e.name), s.Muted.Render(size(t)), w))
		}
		return headline(s, fmt.Sprintf("%d files here", len(z.folded)), "", "", w), blocks{lines}
	default:
		e, ok := byID(get, id)
		if !ok {
			return "", nil
		}
		return fileSay(on, r.board.Plan, im, e, r.details, w)
	}
}

// donePanels are what is next once the installer is made, set large.
func (r *run) donePanels(m *UI, on *look, w int) []string {
	next := steps(on, r.task.Done.Next, min(w-4, prose))
	var big []string
	for i, t := range next { // a row between the steps: they are what the person does now
		if i > 0 && !strings.HasPrefix(ansiStrip(t), " ") {
			big = append(big, "")
		}
		big = append(big, t)
	}
	return m.look.s.Panel("", "", append([]string{on.s.Title.Render("Next"), ""}, big...), w, 0)
}

// doneTiles are the facts of an installer that was made.
func (r *run) doneTiles(m *UI) []tile {
	on := surface(&m.look)
	ok := on.s.Mark(engine.OK)
	out := []tile{{"Installer", "ready", "read back and checked", ok}}
	if d := r.image().Drive; d.ID != "" {
		out = append(out, tile{"Drive", d.ID, driveWords(d), ""})
	}
	out = append(out, tile{"Took", ran(r.board.At.Sub(r.board.Began)), "from the first download", ""})
	return append(out, tile{"Release", m.o.Version, m.o.Channel, ""})
}

// spreadEven divides W into N equal widths with GAP between them; the last takes what is left over.
func spreadEven(w, n, gap int) []int {
	out := make([]int, n)
	each := (w - gap*(n-1)) / n
	for i := range out {
		out[i] = each
	}
	out[n-1] += w - gap*(n-1) - each*n
	return out
}

// heading is what the job is, or how it ended. A layer that could not be made is called by its own name.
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
	return l.s.Error.Render(g.Cross+" ") + l.s.Title.Render(sentence(r.what()))
}

// what is what failed, with the layer's own name where the step's stood.
func (r *run) what() string {
	what := stopOf(r.err).What
	for _, v := range r.board.Steps("") {
		if v.State != work.Failed || v.ID.IsDownload() {
			continue
		}
		for _, ly := range r.board.Plan.Layers {
			if ly.ID == v.Layer && imageLayer(ly) {
				if rest, ok := strings.CutPrefix(what, v.Name); ok {
					return r.image().short(ly) + rest
				}
			}
		}
	}
	return what
}

// time is how long the job has run and has left: "8 min · 10 to 22 min left".
func (r *run) time(m *UI) string {
	s, b := m.look.s, &r.board
	switch {
	case r.done:
		return s.Title.Render(ran(b.At.Sub(b.Began)))
	case b.Idle() && r.failed():
		return s.Warning.Render("waiting for you")
	case b.Idle():
		return s.Warning.Render("paused")
	}
	out := s.Title.Render(ran(m.clock.Sub(b.Began)))
	if t := left(b, m.clock); t != "" {
		out += s.Muted.Render(" · ") + s.Base.Render(t)
	}
	return out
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
		items[i] = strings.Join(even(sentence(strings.TrimSuffix(t, "."))+".", w-in), "\n")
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

// rows are labels and values in two columns, the values bright.
func rows(s style.Styles, rs []engine.Row, w int) []string {
	var out [][2]string
	for _, f := range rs {
		out = append(out, [2]string{f.Label, sentence(f.Value)})
	}
	return facts(s, out, w)
}
