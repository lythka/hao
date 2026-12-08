package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/harmonica"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The stack is the image as layers, the same object on every step of the Make flow. It reads three ways (v): by size, to
// scale; by order, as this job makes it, bottom first; and Build it, how hao install lays the image down on the Mac
// later, one step at a time. No Charm part draws a stack of proportional blocks, so the rows are drawn here; the bars
// beside the downloads are Bubbles progress bars.

// view is how the stack reads.
type view uint8

const (
	bySize view = iota
	byOrder
	byBuild
)

func (v view) name() string { return [...]string{"by size", "by order", "build it"}[v] }

// pick is the person's choice of view. It holds until the step changes.
type pick struct {
	set bool
	at  stage
	v   view
}

// of is the view at stage AT: the person's choice when it was made there, else DEF.
func (p pick) of(at stage, def view, can []view) view {
	if p.set && p.at == at && slices.Contains(can, p.v) {
		return p.v
	}
	if !slices.Contains(can, def) {
		return can[0]
	}
	return def
}

// next is the view after NOW, chosen at AT.
func (p *pick) next(at stage, now view, can []view) {
	i := slices.Index(can, now)
	p.set, p.at, p.v = true, at, can[(i+1)%len(can)]
}

// stack keeps what moves in the stack: each brick's two fronts, the marker on the rail, the sizes counting up, the step bar
// of Build it and the runtime's strip. What it draws is the board's and the image's.
type stack struct {
	fill   map[work.LayerID]*[2]*spring // what is here, what is made
	rail   *spring                      // the row of the layer in work
	count  *spring                      // 0 to 1: sizes and totals counting up to their value
	bar    *spring                      // the step of Build it
	sized  bool                         // the by-size view was open at the last aim
	way    string                       // the runtime's way of running code that its strip shows: aot, jit, int, br
	frames int                          // how far the strip has run
	motion bool
}

// springAt is a spring at AT. Fills and the marker settle quickly; sizes count up as the page's numbers do, in about 0.8 s.
func springAt(at, freq float64) *spring {
	return &spring{s: harmonica.NewSpring(harmonica.FPS(fps), freq, 1), pos: at, to: at}
}

// aim points everything at the bricks KS in view V, with the marker at row RAIL (-1: none) and Build it at STEP.
func (s *stack) aim(ks []brick, v view, rail, step int, motion bool) {
	if s.fill == nil {
		s.fill, s.rail, s.count, s.bar = map[work.LayerID]*[2]*spring{}, springAt(-1, 9), springAt(0, 6), springAt(float64(step), 12)
	}
	s.motion = motion
	for _, k := range ks {
		f := s.fill[k.ID]
		if f == nil {
			f = &[2]*spring{newSpring(0), newSpring(0)}
			s.fill[k.ID] = f
		}
		f[0].aim(k.files, motion)
		f[1].aim(k.made, motion)
	}
	if rail < 0 || s.rail.to < 0 { // the marker appears where the work is; it glides only from layer to layer
		s.rail.pos, s.rail.vel = float64(rail), 0
	}
	s.rail.aim(float64(rail), motion)
	if v == bySize && !s.sized { // the sizes count up again, once, each time the view opens
		s.count.pos, s.count.vel = 0, 0
		s.count.aim(1, motion)
	}
	s.sized = v == bySize
	s.bar.aim(float64(step), motion)
}

func (s *stack) moving() bool {
	if s.fill == nil {
		return false
	}
	for _, f := range s.fill {
		if f[0].moving() || f[1].moving() {
			return true
		}
	}
	return s.rail.moving() || s.count.moving() || s.bar.moving() || s.motion && (s.way == "jit" || s.way == "int" || s.way == "br")
}

func (s *stack) step() {
	if s.fill == nil {
		return
	}
	for _, f := range s.fill {
		f[0].step()
		f[1].step()
	}
	s.rail.step()
	s.count.step()
	s.bar.step()
	if s.way != "" && s.motion {
		s.frames++
	}
}

// fronts are how far brick K's two tones reach now, in W cells.
func (s *stack) fronts(k brick, w int) (made, here int) {
	files, done := k.files, k.made
	if f := s.fill[k.ID]; f != nil {
		files, done = f[0].pos, f[1].pos
	}
	here = min(w, int(files*float64(w)+0.5))
	made = min(here, int(done*float64(w)+0.5))
	if k.files < 1 && here == w { // whole only when it is whole
		here = w - 1
	}
	if k.made < 1 && made == w {
		made = w - 1
	}
	return made, here
}

// counting is how far the sizes have counted, 0 to 1.
func (s *stack) counting() float64 {
	if s.count == nil {
		return 1
	}
	return min(1, max(0, s.count.pos))
}

// scene is what the stack shows now.
type scene struct {
	im      *Image
	ks      []brick // top first
	v       view
	at      int  // the chosen brick, -1 for none
	picture bool // before the job: the layers as they will be, without marks and words
	choose  bool // the layers can be chosen here
	plate   plate
	step    int // Build it's step
	spin    string
	now     time.Time
}

// plate is what stands under the image: the Mac it is for, or the drive while it is erased and written.
type plate struct {
	mark       string
	name, rest string
	word       string
}

// spot is where brick I is on the stack's rows: its row and its columns.
type spot struct{ i, x, y, w int }

const (
	railW     = 4  // the rail, a space, the cursor and a space
	maxBricks = 40 // rows: taller than this, the window gets the rest
	smallMB   = 500
)

// render draws the stack in W by H cells.
func (s *stack) render(l *look, sc scene, w, h int) ([]string, []spot) {
	if sc.im == nil || len(sc.ks) == 0 || w < 30 || h < 3 {
		return nil, nil
	}
	if sc.v == bySize && sc.im.sized() {
		if rows, hits, ok := s.sizedRows(l, sc, w, h); ok {
			return rows, hits
		}
		return s.stripRows(l, sc, w, h)
	}
	if rows, hits, ok := s.orderRows(l, sc, w, h); ok {
		return rows, hits
	}
	return s.stripRows(l, sc, w, h)
}

// heading is the stack's first row: which image, and on the right RIGHT, or the first of SHORTER that fits.
func heading(l *look, sc scene, w int, right string, shorter ...string) string {
	s := l.s
	left := s.Muted.Render("The image")
	if sc.im.Model != "" {
		left = s.Muted.Render("The image for ") + s.Title.Render(sc.im.Model)
	}
	for _, r := range append([]string{right}, shorter...) { // the first that fits: a total stays when its remark does not
		if ansi.StringWidth(left)+2+ansi.StringWidth(r) <= w {
			return spread(left, r, w)
		}
	}
	return left
}

// toned is TEXT in W cells of tones T: what is made solid to cell MADE, what is here pale to cell HERE, the rest a ghost.
// Without colour the tones are glyphs where there is no text.
func toned(l *look, t style.Tones, text string, w, made, here int, bold bool) string {
	text = ansi.Truncate(text+strings.Repeat(" ", max(0, w-ansi.StringWidth(text))), w, "")
	if l.s.NoColor || t.Solid == "" {
		if strings.TrimSpace(text) != "" {
			return text
		}
		g := l.s.Glyphs
		pale := "▒"
		if g.Tier < style.TierUnicode {
			pale = "="
		}
		return strings.Repeat(g.Fill, made) + strings.Repeat(pale, here-made) + strings.Repeat(g.Empty, w-here)
	}
	at := func(fg, bg string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(fg)).Background(lipgloss.Color(bg)).Bold(bold)
	}
	return at(t.OnSolid, t.Solid).Render(ansi.Cut(text, 0, made)) + at(t.OnPale, t.Pale).Render(ansi.Cut(text, made, here)) +
		at(t.OnGhost, t.Ghost).Render(ansi.Cut(text, here, w))
}

// snap moves the front AT of a fill out of the middle of a word of TEXT to the nearer edge of that word, so a name is read
// in one ink: the fill may end between words, never inside one.
func snap(text string, at int) int {
	r := []rune(text)
	if at <= 0 || at >= len(r) || r[at-1] == ' ' || r[at] == ' ' {
		return at
	}
	from, to := at, at
	for from > 0 && r[from-1] != ' ' {
		from--
	}
	for to < len(r) && r[to] != ' ' {
		to++
	}
	if at-from <= to-at {
		return from
	}
	return to
}

// snapped are a brick's fronts moved out of the words of TEXT.
func snapped(text string, made, here int) (int, int) {
	made, here = snap(text, made), snap(text, here)
	return min(made, here), here
}

// tonesOf are the tones of each source on this look.
func tonesOf(l *look) map[work.Source]style.Tones {
	out := map[work.Source]style.Tones{}
	for _, src := range []work.Source{work.GoldenGate, work.Tahoe, work.OCLP, work.Hao} {
		out[src] = l.s.Tones(origin(l, int(src)))
	}
	return out
}

// brickMark is a brick's state in one cell, on the canvas.
func brickMark(l *look, k brick, spin string) string {
	s, g := l.s, l.s.Glyphs
	switch k.cond {
	case condMaking:
		if counted(k.running) {
			return ink(l, origin(l, int(k.Source))).Bold(true).Render(g.Run)
		}
		return spin
	case condDownloading:
		return ink(l, origin(l, int(k.Source))).Bold(true).Render(g.Run)
	case condMade:
		return s.Success.Render(g.Check)
	case condPaused:
		return s.Warning.Render(g.Pause)
	case condFailed:
		return s.Error.Render(g.Cross)
	case condStopped:
		return s.Warning.Render(g.Warn)
	}
	return s.Muted.Render(g.Pending)
}

// styledWord is a brick's state as a word, in the ink of its state.
func (k brick) styledWord(l *look, now time.Time) string {
	s := l.s
	switch k.cond {
	case condFailed:
		return s.Error.Render(k.cond.word())
	case condPaused, condStopped:
		return s.Warning.Render(k.cond.word())
	case condMaking:
		if !counted(k.running) {
			return s.Base.Render("making, " + ran(k.since(now)))
		}
		return s.Base.Render(k.cond.word())
	case condDownloading:
		return s.Base.Render(k.cond.word())
	}
	return s.Muted.Render(k.cond.word())
}

// sizedRows is the by-size view: each layer's rows to scale, the small ones side by side in one band, the names beside,
// and the four sources' totals under it. It reports false when there is no room for it.
func (s *stack) sizedRows(l *look, sc scene, w, h int) ([]string, []spot, bool) {
	st, im, count := l.s, sc.im, s.counting()
	words := im.Words
	var big, small []int
	for i, k := range sc.ks {
		if k.mb < smallMB {
			small = append(small, i)
		} else {
			big = append(big, i)
		}
	}
	marks := 0
	if !sc.picture {
		marks = 2
	}
	const sizeW = 7
	nameW := ansi.StringWidth(words.Band) // the small ones' name on one row where there is room
	for _, k := range sc.ks {
		nameW = max(nameW, ansi.StringWidth(im.short(k.Layer)))
	}
	// From 70 cells the names are a column beside the bricks; under that they are on the bricks.
	inside := w < 70
	namesW := min(marks+nameW+2+sizeW, w-railW-1-12)
	bw := w - railW - 1 - namesW
	if inside {
		namesW, bw = w-railW, w-railW
	}
	var band []string
	if words.Band != "" && len(small) > 0 {
		band = wrap(words.Band, max(8, namesW-marks-2-sizeW))
	}
	bandRows := max(len(band), min(1, len(small)))
	if inside && len(small) > 0 {
		bandRows = 1 + len(band) // the bricks, and their names under them
	}

	total := words.Bytes()
	headRight := st.Title.Render(size(int64(float64(total) * count)))
	headTotal := headRight
	if t := words.ToScale; len(t) > 0 {
		if rest, ok := strings.CutPrefix(t[0], size(total)); ok {
			headRight += st.Muted.Render(rest)
		}
	}
	say := ""
	if len(words.ToScale) > 1 {
		say = words.ToScale[1]
		if !sc.choose { // a sentence that asks for a click, only where a click does something
			if i := strings.LastIndex(say, ". "); i > 0 && strings.HasPrefix(say[i+2:], "Click") {
				say = say[:i+1]
			}
		}
	}
	sayRows := wrap(say, w-railW)
	totals := s.totals(l, sc, w-railW, count)
	plateRows := 0
	if sc.plate.name != "" {
		plateRows = 1
	}
	fixed := 2 + 1 + len(totals) + plateRows // the heading and a blank row; a blank row and the totals; the plate
	need := len(big) + bandRows
	room := h - fixed - len(sayRows) - 1
	if say == "" || room < need+4 {
		sayRows, room = nil, h-fixed
	}
	if room < need {
		return nil, nil, false
	}
	B := min(room, maxBricks)
	sizes := make([]int64, len(big))
	for j, i := range big {
		sizes[j] = sc.ks[i].mb
	}
	rowsOf := spread1(sizes, B-bandRows)

	out := []string{heading(l, sc, w, headRight, headTotal)}
	if len(sayRows) > 0 {
		out = append(out, "")
		for _, t := range sayRows {
			out = append(out, strings.Repeat(" ", railW)+st.Muted.Render(t))
		}
	}
	out = append(out, "")
	var hits []spot
	tones := tonesOf(l)
	// name is a layer's name and its size, counted up, beside its rows; MARK is its state, or room for one.
	name := func(mark, label string, bytes int64, chosen bool) string {
		ink := st.Base
		if chosen {
			ink = st.Title
		}
		return mark + spread(ink.Render(label), st.Title.Render(size(int64(float64(bytes)*count))), namesW-marks)
	}
	markOf := func(i int) string {
		if marks == 0 {
			return ""
		}
		if i < 0 {
			return "  "
		}
		return brickMark(l, sc.ks[i], sc.spin) + " "
	}
	cursor := func(on bool) string {
		if on {
			return "  " + st.Focus.Render(st.Glyphs.Focus) + " "
		}
		return strings.Repeat(" ", railW)
	}
	drawBand := func() {
		mbs := make([]int64, len(small))
		for j, i := range small {
			mbs[j] = sc.ks[i].mb
		}
		widths := spread1(mbs, bw-(len(small)-1))
		chosen, cells := -1, 0
		var segs []string
		for j, i := range small {
			k := sc.ks[i]
			made, here := s.fronts(k, widths[j])
			segs = append(segs, toned(l, tones[k.Source], "", widths[j], made, here, false))
			hits = append(hits, spot{i, railW + cells, len(out), widths[j]})
			cells += widths[j] + 1
			if i == sc.at {
				chosen = i
			}
		}
		label, bytes, mark := band, int64(0), markOf(-1)
		for _, i := range small {
			bytes += sc.ks[i].mb * 1_000_000
		}
		if chosen >= 0 { // the chosen one by its own name
			label, bytes, mark = []string{im.short(sc.ks[chosen].Layer)}, sc.ks[chosen].mb*1_000_000, markOf(chosen)
		}
		if inside { // the bricks, then their names
			out = append(out, cursor(chosen >= 0)+strings.Join(segs, " "))
			for r, t := range label {
				if r == 0 {
					out = append(out, cursor(false)+name(mark, t, bytes, chosen >= 0))
				} else {
					out = append(out, cursor(false)+strings.Repeat(" ", marks)+st.Base.Render(t))
				}
			}
			for range bandRows - 1 - len(label) {
				out = append(out, "")
			}
			return
		}
		for r := range bandRows {
			row := cursor(chosen >= 0 && r == 0) + strings.Join(segs, " ")
			if r > 0 {
				row = cursor(false) + strings.Repeat(" ", bw)
			}
			switch {
			case r == 0 && len(label) > 0:
				row += " " + name(mark, label[0], bytes, chosen >= 0)
			case r < len(label):
				row += " " + strings.Repeat(" ", marks) + st.Base.Render(label[r])
			}
			out = append(out, row)
		}
	}
	bandAt := -1
	if len(small) > 0 {
		bandAt = small[len(small)-1] // where the last of them is: just over Recovery
	}
	j := 0
	for i := range sc.ks {
		if i == bandAt {
			drawBand()
		}
		if j >= len(big) || big[j] != i {
			continue
		}
		k, rows := sc.ks[i], rowsOf[j]
		j++
		made, here := s.fronts(k, bw)
		label := (rows - 1) / 2
		if inside {
			label = 0
		}
		hits = append(hits, spot{i, railW, len(out) + label, bw})
		label0 := ""
		if inside { // its name and size on its first row; its fill ends between their words
			mark := ""
			if marks > 0 {
				mark = ansi.Strip(brickMark(l, k, ansi.Strip(sc.spin))) + " "
			}
			sz := size(int64(float64(k.mb*1_000_000) * count))
			label0 = " " + mark + im.short(k.Layer)
			label0 += strings.Repeat(" ", max(1, bw-ansi.StringWidth(label0)-ansi.StringWidth(sz)-1)) + sz
			made, here = snapped(label0, made, here)
		}
		for r := range rows {
			text := ""
			if r == 0 {
				text = label0
			}
			row := cursor(i == sc.at && r == label) + toned(l, tones[k.Source], text, bw, made, here, i == sc.at)
			if !inside && r == label {
				row += " " + name(markOf(i), im.short(k.Layer), k.mb*1_000_000, i == sc.at)
			}
			out = append(out, row)
		}
	}
	if plateRows > 0 {
		out = append(out, strings.Repeat(" ", railW)+sc.plate.render(l, w-railW))
	}
	out = append(out, "")
	for _, t := range totals {
		out = append(out, strings.Repeat(" ", railW)+t)
	}
	return out, hits, true
}

// spread1 divides N among SIZES in proportion, each at least one, the rest by the largest remainder.
func spread1(sizes []int64, n int) []int {
	out := make([]int, len(sizes))
	if len(sizes) == 0 {
		return out
	}
	var total int64
	for _, x := range sizes {
		total += max(x, 1)
	}
	want := make([]float64, len(sizes))
	sum := 0
	for i, x := range sizes {
		want[i] = float64(max(x, 1)) / float64(total) * float64(n)
		out[i] = max(1, int(want[i]))
		sum += out[i]
	}
	for sum < n {
		best := 0
		for i := range out {
			if want[i]-float64(out[i]) > want[best]-float64(out[best]) {
				best = i
			}
		}
		out[best]++
		sum++
	}
	for sum > n {
		best := -1
		for i := range out {
			if out[i] > 1 && (best < 0 || want[i]-float64(out[i]) < want[best]-float64(out[best])) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		out[best]--
		sum--
	}
	return out
}

// totals are the four sources' shares of the image: a bar in their colours, then each share, as far as they have counted.
func (s *stack) totals(l *look, sc scene, w int, count float64) []string {
	st, g := l.s, l.s.Glyphs
	var srcs []work.Source
	var mbs []int64
	var names []string
	for _, src := range []work.Source{work.GoldenGate, work.Tahoe, work.OCLP, work.Hao} {
		if x, ok := sc.im.Words.Source(sourceKey[src]); ok && x.MB > 0 {
			srcs, mbs, names = append(srcs, src), append(mbs, x.MB), append(names, x.Name)
		}
	}
	if len(srcs) == 0 {
		return nil
	}
	cells := spread1(mbs, w-(len(srcs)-1))
	var bar strings.Builder
	shown, used := int(float64(w)*count+0.5), 0
	for i, src := range srcs {
		n := min(cells[i], max(0, shown-used))
		full := g.Fill
		if st.NoColor { // the letter of its name, so that the parts are told apart
			full = names[i][:1]
		}
		bar.WriteString(ink(l, origin(l, int(src))).Render(strings.Repeat(full, n)) + strings.Repeat(" ", cells[i]-n))
		if i < len(srcs)-1 {
			bar.WriteString(" ")
		}
		used += cells[i] + 1
	}
	out := []string{bar.String()}
	line, lineW := "", 0
	for i, src := range srcs {
		part := ink(l, origin(l, int(src))).Render(g.Swatch) + " " + st.Title.Render(size(int64(float64(mbs[i]*1_000_000)*count))) + " " + st.Muted.Render(names[i])
		pw := ansi.StringWidth(part)
		if lineW > 0 && lineW+3+pw > w {
			out = append(out, line)
			line, lineW = "", 0
		}
		if lineW > 0 {
			line, lineW = line+"   ", lineW+3
		}
		line, lineW = line+part, lineW+pw
	}
	return append(out, line)
}

// render is the plate in W cells: on the overlay's ground, quiet, with what is done to it at the right.
func (p plate) render(l *look, w int) string {
	st := l.s
	ground := func(s lipgloss.Style) lipgloss.Style {
		if st.NoColor {
			return s
		}
		return s.Background(lipgloss.Color(st.Tokens.Overlay))
	}
	text := ground(lipgloss.NewStyle()).Render(" ")
	if p.mark != "" {
		text += p.mark + ground(lipgloss.NewStyle()).Render(" ")
	}
	text += ground(st.Base.Bold(true)).Render(p.name)
	if p.rest != "" {
		text += ground(st.Muted).Render("  " + p.rest)
	}
	right := ""
	if p.word != "" {
		right = ground(st.Muted).Render(p.word + " ")
	}
	if p.rest != "" && ansi.StringWidth(text)+ansi.StringWidth(right) > w { // what does not fit goes whole, never cut
		p.rest = ""
		return p.render(l, w)
	}
	gap := w - ansi.StringWidth(text) - ansi.StringWidth(right)
	if gap < 1 {
		right, gap = "", w-ansi.StringWidth(text)
	}
	return ansi.Truncate(text+ground(lipgloss.NewStyle()).Render(strings.Repeat(" ", max(0, gap)))+right, w, "")
}

// orderRows is a row for each layer, in its place in the image: the rail at the left with the marker at the layer in work,
// the layer as a cell in its tones with its mark, its word, and a quiet size. In Build it what is laid is solid and the
// rest an outline, the marker at the step's layer. It reports false when there is no room for it.
func (s *stack) orderRows(l *look, sc scene, w, h int) ([]string, []spot, bool) {
	st, g, im := l.s, l.s.Glyphs, sc.im
	n := len(sc.ks)
	plateRows := 0
	if sc.plate.name != "" {
		plateRows = 1
	}
	if h < 2+n+plateRows {
		return nil, nil, false
	}
	gap := 0
	if h >= 2+2*n-1+plateRows && h >= 24 {
		gap = 1
	}
	sized := im.sized()
	right := ""
	if sized {
		right = st.Muted.Render("GB")
	}
	title := heading(l, sc, w, right)
	if sc.v == byBuild {
		title = spread(st.Muted.Render("How hao install lays it down on the MacBook Pro"), right, w)
	}
	nameW := 0
	for _, k := range sc.ks {
		nameW = max(nameW, ansi.StringWidth(im.short(k.Layer)))
	}
	marks := 2
	if sc.picture || sc.v == byBuild {
		marks = 0
	}
	cellW := 1 + marks + nameW + 1
	sizeW := 0
	if sized {
		sizeW = 6
	}
	wordW := max(0, w-railW-cellW-1-sizeW)
	laid, sealed, here := s.laid(sc)
	railRow := -1
	switch {
	case sc.v == byBuild:
		railRow = here
	case s.rail != nil && s.rail.pos >= 0:
		railRow = int(s.rail.pos + 0.5)
	}
	tones := tonesOf(l)
	out := []string{title, ""}
	var hits []spot
	for i, k := range sc.ks {
		if i > 0 && gap > 0 {
			out = append(out, st.Separator.Render(g.VRule))
		}
		made, have := s.fronts(k, cellW)
		word := ""
		switch {
		case sc.v == byBuild:
			made, have = 0, 0
			if laid[k.ID] {
				made, have = cellW, cellW
			}
			if sealed && im.sealed(k.ID) && laid[k.ID] {
				word = st.Muted.Render("sealed")
			}
		case sc.picture:
		default:
			word = k.styledWord(l, sc.now)
			for _, short := range []string{"on the MacBook Pro", "later"} { // a long word gives up words, never letters
				if k.cond == condLater && ansi.StringWidth(word) > wordW+sizeW {
					word = st.Muted.Render(short)
				}
			}
		}
		text := " "
		if marks > 0 {
			text += ansi.Strip(brickMark(l, k, ansi.Strip(sc.spin))) + " "
		}
		text += im.short(k.Layer)
		if sc.v != byBuild {
			made, have = snapped(text, made, have)
		}
		rail := st.Separator.Render(g.VRule)
		if i == railRow {
			rail = ink(l, origin(l, int(k.Source))).Bold(true).Render("●")
			if g.Tier < style.TierUnicode || st.NoColor {
				rail = st.Focus.Render("*")
			}
		}
		cur := " "
		if i == sc.at {
			cur = st.Focus.Render(g.Focus)
		}
		row := rail + " " + cur + " " + toned(l, tones[k.Source], text, cellW, made, have, i == sc.at || i == railRow)
		sz := ""
		if sized {
			sz = st.Muted.Render(cell(g, gbColumn(k.mb*1_000_000), sizeW, true))
		}
		if ww := ansi.StringWidth(word); ww <= wordW {
			row += " " + word + strings.Repeat(" ", wordW-ww) + sz
		} else { // a long word takes the size's place
			row += " " + word
		}
		hits = append(hits, spot{i, railW, len(out), w - railW})
		out = append(out, row)
	}
	if plateRows > 0 {
		out = append(out, strings.Repeat(" ", railW)+sc.plate.render(l, w-railW))
	}
	// Where rows are left, whose the layers are: the four sources' shares, as the by-size view has them.
	if totals := s.totals(l, sc, w-railW, 1); sized && len(totals) > 0 && len(out)+1+len(totals) <= h {
		out = append(out, "")
		for _, t := range totals {
			out = append(out, strings.Repeat(" ", railW)+t)
		}
	}
	return out, hits, true
}

// laid are the layers Build it has laid by its step, whether the System is sealed by then, and the brick the step is on.
func (s *stack) laid(sc scene) (laid map[work.LayerID]bool, sealed bool, here int) {
	laid, here = map[work.LayerID]bool{}, -1
	steps := sc.im.Words.Steps
	if sc.v != byBuild || len(steps) == 0 {
		return laid, false, -1
	}
	at := min(max(sc.step, 0), len(steps)-1)
	for _, b := range steps[:at+1] {
		for _, a := range b.Adds {
			laid[work.LayerID(a)] = true
		}
		sealed = sealed || b.Seal
	}
	here = slices.IndexFunc(sc.ks, func(k brick) bool { return string(k.ID) == steps[at].Layer })
	return laid, sealed, here
}

// strip is the stack where there is no room for a row per layer: one row, the layers side by side from the bottom one at
// the left, to scale by size, and under it the layer in work or the chosen one.
func (s *stack) stripRows(l *look, sc scene, w, h int) ([]string, []spot) {
	st, im := l.s, sc.im
	n := len(sc.ks)
	if w-railW < 2*n {
		return nil, nil
	}
	sizes := make([]int64, n)
	for j := range sc.ks {
		sizes[j] = 1
		if sc.v == bySize && im.sized() {
			sizes[j] = sc.ks[n-1-j].mb
		}
	}
	widths := spread1(sizes, w-railW-(n-1))
	laid, _, here := s.laid(sc)
	tones := tonesOf(l)
	var row strings.Builder
	var hits []spot
	x := railW
	for j := range n {
		i := n - 1 - j // the bottom layer at the left
		k := sc.ks[i]
		made, have := s.fronts(k, widths[j])
		if sc.v == byBuild {
			made, have = 0, 0
			if laid[k.ID] {
				made, have = widths[j], widths[j]
			}
		}
		if j > 0 {
			row.WriteString(" ")
		}
		row.WriteString(toned(l, tones[k.Source], "", widths[j], made, have, false))
		hits = append(hits, spot{i, x, 1, widths[j]})
		x += widths[j] + 1
	}
	right := ""
	if sc.v == bySize && im.sized() {
		right = st.Title.Render(size(int64(float64(im.Words.Bytes()) * s.counting())))
	}
	out := []string{heading(l, sc, w, right), strings.Repeat(" ", railW) + row.String()}
	focus := sc.at
	if focus < 0 {
		focus = lit(sc.ks)
	}
	if sc.v == byBuild {
		focus = here
	}
	if focus >= 0 && h > 2 {
		k := sc.ks[focus]
		line := st.Base.Bold(true).Render(im.short(k.Layer))
		if !sc.picture && sc.v != byBuild {
			line = brickMark(l, k, sc.spin) + " " + line + "  " + k.styledWord(l, sc.now)
		}
		out = append(out, strings.Repeat(" ", railW)+line)
	}
	if sc.plate.name != "" && len(out) < h {
		out = append(out, strings.Repeat(" ", railW)+sc.plate.render(l, w-railW))
	}
	return out, hits
}

// buildSay is the step of Build it the person is at, in W cells: "Layer 7 of 10", its title and its sentence, the parts it
// works on, and a bar of the steps.
func (s *stack) buildSay(l *look, sc scene, w int) []string {
	st, steps := l.s, sc.im.Words.Steps
	if len(steps) == 0 {
		return nil
	}
	at := min(max(sc.step, 0), len(steps)-1)
	b := steps[at]
	out := []string{st.Muted.Render(fmt.Sprintf("%s  ·  step %d of %d", b.Tag, at+1, len(steps))), st.Title.Render(b.Title)}
	for _, t := range wrap(b.Text, min(w, prose)) {
		out = append(out, st.Base.Render(t))
	}
	var parts []string
	for _, key := range b.Parts {
		for _, ly := range sc.im.Words.Layers {
			for _, p := range ly.Parts {
				if p.Key == key {
					parts = append(parts, ink(l, sourceColour(l, p.Source)).Render(st.Glyphs.Swatch)+" "+st.Base.Render(p.Title))
				}
			}
		}
	}
	if len(parts) > 0 {
		out = append(out, strings.Join(parts, "   "))
	}
	return append(out, "", s.stepBar(l, len(steps), w))
}

// stepBar is a segment for each step of Build it, lit to the step the person is at.
func (s *stack) stepBar(l *look, n, w int) string {
	st := l.s
	each := max(1, (min(w, 60)-(n-1))/n)
	pos := 0.0
	if s.bar != nil {
		pos = s.bar.pos
	}
	full, thin := "━", "━"
	if st.Glyphs.Tier < style.TierUnicode || st.NoColor {
		full, thin = "=", "-"
	}
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteString(" ")
		}
		on := min(each, max(0, int((pos+1-float64(i))*float64(each)+0.5)))
		b.WriteString(st.Focus.Render(strings.Repeat(full, on)) + st.Separator.Render(strings.Repeat(thin, each-on)))
	}
	return b.String()
}

// sourceColour is the colour of the source KEY in the words: gg, ta, oc, ha; the Mac's is the strong border.
func sourceColour(l *look, key string) string {
	if i := slices.Index(sourceKey[:], key); i >= 0 && key != "" {
		return origin(l, i)
	}
	return l.s.Tokens.BorderStrong
}
