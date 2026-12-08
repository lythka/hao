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

// compose is the job in H rows, and the places in it that can be clicked.
func (r *run) compose(m *UI, h int) ([]string, []place) {
	l, lay := &m.look, m.lay
	if r.showLog {
		return r.log.view(l, "Log", lay.w, h), nil
	}
	on := surface(l)
	sc := r.scene(m)
	left := func(w, h int) ([]string, []place) { return r.leftPanels(m, on, w, h) }
	right := func(w, h int) ([]string, []place) { return stackPanel(l, &r.stack, sc, nil, w, h) }
	if r.done && r.installer() { // how it ended is in the page's tiles and in the first panel: nothing on the canvas
		return workBand(lay, h, narrowStack(h), left, right)
	}
	out := []string{spread(r.heading(l), r.time(m), lay.w)}
	if r.done {
		out = append(out, "")
	} else {
		out = append(out, gauge(l, lay.w, r.board.Fraction()), "")
	}
	rows, places := workBand(lay, h-len(out), narrowStack(h-len(out)), left, right)
	for i := range places {
		places[i].y += len(out)
	}
	return append(out, rows...), places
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
		body := r.ending(on, inner)
		if r.installer() { // what failed is the panel's title; on other pages it is the page's heading
			body = append([]string{r.heading(on), ""}, body...)
		}
		top = l.s.Panel("", "", body, w, 0)
	case len(get) > 0:
		top, places = r.downloadsPanel(m, on, get, w, h, 0)
	}
	room := h - len(top)
	if len(top) > 0 {
		room--
	}
	downloading := len(get) > 0 && !r.done
	if downloading && room < 6 && r.listing(get).done { // every download is here: its one row gives way to what is made now
		top, places, room = nil, nil, h
	}
	var lines []string
	head, b := "", blocks(nil)
	if room >= 6 {
		var cut bool
		head, b = r.explain(m, on, get, ks, inStack, inner)
		lines, cut = b.fit(room - 2 - 2)
		if cut { // the row that says so, and a blank one over it, are counted; it is not said over nothing
			if short, _ := b.fit(room - 2 - 2 - 2); len(short) > 0 {
				lines = append(short, "", on.s.Muted.Render("enter shows all of it"))
			}
		}
	}
	switch {
	case downloading && (room < 6 || len(lines) == 0 && len(b) > 0):
		// no room for what the chosen one is, and a title over nothing says nothing: the downloads have every row
		return r.downloadsPanel(m, on, get, w, h, h)
	case room < 6: // the one panel reaches the band's last row
		return fitPanel(l.s, top, w, h), places
	}
	say := l.s.Panel("", "", append([]string{head, ""}, lines...), w, room)
	if len(top) > 0 {
		top = append(top, "")
	}
	return append(top, say...), places
}

// fitPanel is PANEL, drawn W wide, made H rows high: rows of its surface are added before its last one.
func fitPanel(s style.Styles, panel []string, w, h int) []string {
	if len(panel) < 2 || len(panel) >= h {
		return panel
	}
	blank := s.Panel("", "", nil, w, 3)[1]
	out := slices.Clone(panel[:len(panel)-1])
	for len(out) < h-1 {
		out = append(out, blank)
	}
	return append(out, panel[len(panel)-1])
}

// downloadsPanel is the downloads' panel W wide in a column of H rows, and where its rows are: as tall as its rows, or
// TALL rows when that is not 0. The rows are a list with a row between two where every download of the job would fit
// that way, so the list is set one way from the job's first moment to its last and only folds.
func (r *run) downloadsPanel(m *UI, on *look, get []entry, w, h, tall int) ([]string, []place) {
	inStack := r.inStack(get)
	z := r.listing(get)
	room := max(3, h*3/5-2)
	if h < 14 || tall > 0 { // no room for what the chosen one is: the downloads have it all
		room = h - 2
	}
	airy := 1+3*len(get) <= room
	rows, of := downloadRows(on, z, r.row(get), w-4, !inStack && !m.inMenu, airy, m.spin.View(), m.clock)
	if len(rows) > room && len(rows) > 1 && of[1] == "" { // no room: the row under the heading goes first
		rows, of = slices.Delete(rows, 1, 2), slices.Delete(of, 1, 2)
	}
	if len(rows) > room { // the chosen row stays in sight
		at := max(0, slices.Index(of, r.row(get)))
		from := max(0, min(at-room/2, len(rows)-room))
		rows, of = rows[from:from+room], of[from:from+room]
	}
	var places []place
	for i, id := range of {
		if id != "" && (i == 0 || of[i-1] != id) {
			places = append(places, place{"row:" + id, 0, 1 + i, w})
		}
	}
	return m.look.s.Panel("", "", rows, w, tall), places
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
		return fileSay(on, r.board.Plan, im, ks, e, r.details, w, m.spin.View(), m.clock)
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
	return &work.Stop{What: "hao could not finish", Why: text, Do: []string{"press l to read the log", "make a report in Update and send it to us"}, Err: err}
}

// rows are labels and values in two columns, the values bright.
func rows(s style.Styles, rs []engine.Row, w int) []string {
	var out [][2]string
	for _, f := range rs {
		out = append(out, [2]string{f.Label, sentence(f.Value)})
	}
	return facts(s, out, w)
}
