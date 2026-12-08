package tui

import (
	"fmt"
	"io"
	"strings"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// The smallest window every screen fits whole.
const minW, minH = 80, 24

const (
	top      = 2   // the header and the sources' line
	menuW    = 22  // the menu at the left
	sideFrom = 100 // columns of the window from which it is there; under that the pages are in the header
	gutter   = 2   // between two columns of the grid
	prose    = 72  // the widest a paragraph is set
	grid     = 12  // the page's columns
	pairFrom = 100 // columns of the page from which the work band has two panels
)

// The bands of a page, from the top: the opening (the first step only), the facts, the work, the next; one blank row
// between two of them.
const (
	openingH = 6
	factsH   = 4
	nextH    = 3
)

// layout is where things are, from the window's size alone. Everything fills the window, to two cells before its right
// edge.
type layout struct {
	fits        bool
	side        bool // the menu is a column at the left
	x, w, h     int  // the page: its first column and its size
	left, right int  // the work band's two panels, 7 and 5 columns of the grid; right is 0 when there is one column
	cols        []int
}

func newLayout(w, h int) layout {
	l := layout{fits: w >= minW && h >= minH, side: w >= sideFrom, x: 2, h: h - top - 1}
	if l.side {
		l.x = menuW + 3
	}
	l.w = max(1, w-l.x-2)
	l.cols = style.Ratio(l.w, gutter, slicesRepeat(1, grid)...)
	l.left = l.w
	if l.w >= pairFrom { // under that a question's rows would wrap in seven columns
		_, l.left = l.span(0, 7)
		_, l.right = l.span(7, 5)
	}
	return l
}

// span is N columns of the grid from column C: where they start and how wide they are, gutters inside included.
func (l layout) span(c, n int) (x, w int) {
	for i := range c {
		x += l.cols[i] + gutter
	}
	for i := c; i < c+n && i < len(l.cols); i++ {
		w += l.cols[i]
	}
	return x, w + gutter*(n-1)
}

// bandRows are the rows of a page's bands in H rows: each is 0 when it is left out. The opening goes first when rows are
// short, then the facts; the work keeps at least WORK rows, and the next band stays while the work has them.
func bandRows(h int, opening, facts, next bool, work int) (o, f, wk, n int) {
	if next {
		n = nextH
	}
	rest := func() int {
		r := h
		for _, b := range []int{o, f, n} {
			if b > 0 {
				r -= b + 1
			}
		}
		return r
	}
	if facts {
		if f = factsH; rest() < work {
			f = 0
		}
	}
	if opening {
		if o = openingH; rest() < work {
			o = 0
		}
	}
	if n > 0 && rest() < work {
		n = 0
	}
	return o, f, max(1, rest()), n
}

// about is how wide what is said about a choice is.
func (l layout) about() int {
	if l.right > 0 {
		return l.right
	}
	return l.w
}

// beside sets a page's two columns next to each other, or the second under the first when there is room for it in H rows.
func beside(l layout, left, right []string, h int) []string {
	left = strings.Split(strings.Join(left, "\n"), "\n")
	switch {
	case l.right > 0:
		return joinBeside(fit(left, l.left, max(len(left), len(right)), ""), right, l.left+gutter)
	case len(right) == 0 || len(left)+1+len(right) > h:
		return left
	}
	return append(append(left, ""), right...)
}

// fit makes ROWS exactly W by H cells: a longer row is cut with a mark, missing ones are blank.
func fit(rows []string, w, h int, more string) []string {
	rows = strings.Split(strings.Join(rows, "\n"), "\n")
	out := make([]string, h)
	for i := range out {
		row := ""
		if i < len(rows) {
			row = ansi.Truncate(rows[i], w, more)
		}
		out[i] = row + strings.Repeat(" ", max(0, w-ansi.StringWidth(row)))
	}
	return out
}

// joinBeside puts RIGHT next to LEFT, from column X.
func joinBeside(left, right []string, x int) []string {
	out := make([]string, max(len(left), len(right)))
	for i := range out {
		if i < len(left) {
			out[i] = left[i]
		}
		if i < len(right) {
			out[i] += strings.Repeat(" ", max(1, x-ansi.StringWidth(out[i]))) + right[i]
		}
	}
	return out
}

// spread puts RIGHT at the end of a row W wide that starts with LEFT.
func spread(left, right string, w int) string {
	gap := w - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 2 {
		return left
	}
	return left + strings.Repeat(" ", gap) + right
}

// cell is TEXT in exactly W cells, at the left, or at the right for numbers.
func cell(g style.Glyphs, text string, w int, right bool) string {
	text = g.Truncate(text, w)
	pad := strings.Repeat(" ", max(0, w-ansi.StringWidth(text)))
	if right {
		return pad + text
	}
	return text + pad
}

// choice is a row of a pane's list: a name, and what it is set to at the right.
type choice struct {
	id, name, value string
	quiet           bool   // the value is a state, not a setting: it is in the quiet ink
	about           string // a line under it, quiet: what it is; a picker whose rows have one leaves a row between them
}

// FilterValue implements list.Item.
func (c choice) FilterValue() string { return c.name }

// picker is a pane's list: Bubbles' list, drawn with the app's cursor. Only the pane with the keys shows the cursor; the
// other shows its chosen row in bold, so there is one cursor on the screen.
type picker struct {
	l    list.Model
	rows []choice
}

func newPicker(rows []choice) picker {
	p := picker{l: list.New(nil, choiceRow{}, 40, len(rows))}
	p.l.SetShowTitle(false)
	p.l.SetShowHelp(false)
	p.l.SetShowStatusBar(false)
	p.l.SetShowPagination(false)
	p.l.SetFilteringEnabled(false)
	p.l.DisableQuitKeybindings()
	p.set(rows)
	return p
}

// set replaces the rows and keeps the cursor on the row it was on.
func (p *picker) set(rows []choice) {
	was := p.id()
	p.rows = rows
	items := make([]list.Item, len(rows))
	at := 0
	for i, r := range rows {
		items[i] = r
		if r.id == was {
			at = i
		}
	}
	p.l.SetItems(items)
	p.l.Select(at)
}

// id is the chosen row's.
func (p *picker) id() string {
	if c, ok := p.l.SelectedItem().(choice); ok {
		return c.id
	}
	return ""
}

func (p *picker) to(id string) {
	for i, r := range p.rows {
		if r.id == id {
			p.l.Select(i)
		}
	}
}

func (p *picker) move(by int) {
	p.l.Select(max(0, min(len(p.rows)-1, p.l.Index()+by)))
}

// view is the rows in W by H cells (H 0: as many as there are), the cursor shown when FOCUSED.
func (p *picker) view(s style.Styles, w, h int, focused bool) []string {
	if h <= 0 {
		h = p.rowsH()
	}
	l := p.l
	l.SetDelegate(choiceRow{s, focused, p.tall()})
	l.SetSize(w, h+p.stride()-1) // Bubbles counts the row after the last one too
	return strings.Split(l.View(), "\n")[:h]
}

// fitted is the list and LINES under it in a panel's H rows (0: all of them): the line under each row goes first when
// there is no room, then LINES, which say more about the chosen row; every row stays on the screen.
// STRIDE is the rows each of them takes, as drawn.
func (p *picker) fitted(s style.Styles, w, h int, focused bool, lines []string) (out []string, stride int) {
	room := h - 4 // the panel's edges, its title and a blank row
	if h <= 0 || p.rowsH()+1+len(lines) <= room {
		return append(append(p.view(s, w, 0, focused), ""), lines...), p.stride()
	}
	q := *p
	q.rows = make([]choice, len(p.rows))
	for i, r := range p.rows {
		r.about = ""
		q.rows[i] = r
	}
	switch {
	case len(lines) > 0 && len(q.rows)+1+len(lines) <= room:
		return append(append(q.view(s, w, 0, focused), ""), lines...), 1
	case p.rowsH() <= room:
		return p.view(s, w, 0, focused), p.stride()
	}
	return q.view(s, w, min(room, len(q.rows)), focused), 1
}

// tall reports rows with a line under each.
func (p *picker) tall() bool { return len(p.rows) > 0 && p.rows[0].about != "" }

// rowsH is how many rows the list takes.
func (p *picker) rowsH() int {
	if p.tall() {
		return 3*len(p.rows) - 1
	}
	return len(p.rows)
}

// stride is how many rows one of them takes, with the row between.
func (p *picker) stride() int {
	if p.tall() {
		return 3
	}
	return 1
}

type choiceRow struct {
	s       style.Styles
	focused bool
	tall    bool
}

func (r choiceRow) Height() int {
	if r.tall {
		return 2
	}
	return 1
}

func (r choiceRow) Spacing() int {
	if r.tall {
		return 1
	}
	return 0
}

func (choiceRow) Update(tea.Msg, *list.Model) tea.Cmd { return nil }

func (r choiceRow) Render(w io.Writer, l list.Model, i int, it list.Item) {
	s, c := r.s, it.(choice)
	name, value, mark := s.Base, s.Base, " "
	if c.quiet {
		value = s.Muted
	}
	if i == l.Index() {
		name = s.Title
		if r.focused {
			mark = s.Focus.Render(s.Glyphs.Focus)
		}
	}
	room := l.Width() - 2
	v := ""
	if c.value != "" && room-ansi.StringWidth(c.name)-2 >= ansi.StringWidth(c.value) {
		v = value.Render(c.value)
	}
	fmt.Fprint(w, mark+" "+name.Render(cell(s.Glyphs, c.name, room-ansi.StringWidth(v), false))+v)
	if r.tall {
		about := ""
		if ansi.StringWidth(c.about) <= room { // a line that does not fit whole is left out, not cut
			about = c.about
		}
		fmt.Fprint(w, "\n  "+s.Muted.Render(about))
	}
}

// block is a panel drawn W wide and H tall; H 0 is as tall as its content.
type block func(w, h int) []string

// pair sets the work band's two panels: 7 and 5 columns of the grid side by side, both H tall; in one column the second
// under the first, reaching the band's last row, or left out when there are fewer than six rows for it and the first
// reaches the last row instead. It says where the second one is: X and Y, or -1 when it is not there.
func pair(l layout, h int, a, b block) (out []string, bx, by int) {
	if l.right > 0 {
		x, _ := l.span(7, 5)
		return joinBeside(fit(a(l.left, h), l.left, h, ""), fit(b(l.right, h), l.right, h, ""), x), x, 0
	}
	top := a(l.w, 0)
	if rest := h - len(top) - 1; rest >= 6 {
		return append(append(top, ""), b(l.w, rest)...), 0, len(top) + 1
	}
	return a(l.w, h), -1, -1
}

// tile is one fact: its label, its value, a line about it, and that line's mark ("" for none).
type tile struct{ label, value, status, mark string }

// factsBand is the facts band: TILES of equal width on the grid, four rows each (a quiet label, a bright value, a line
// with its mark), three or four to the row; in a window without the menu column the first two. It is empty when a value
// does not fit whole.
func factsBand(s style.Styles, l layout, tiles []tile) []string {
	if len(tiles) == 0 {
		return nil
	}
	if !l.side || len(tiles) == 1 { // a window without the menu column: the first two
		tiles = tiles[:min(2, len(tiles))]
	}
	n := len(tiles)
	var ws []int
	for i := range n {
		_, w := l.span(i*grid/n, grid/n)
		ws = append(ws, w)
	}
	if !l.side {
		ws = style.Ratio(l.w, gutter, slicesRepeat(1, n)...)
	}
	var row [][]string
	o := s.OnSurface()
	for i, t := range tiles {
		line := o.Muted.Render(t.status)
		if t.mark != "" && t.status != "" { // a mark is never alone
			line = t.mark + o.Base.Render(" "+t.status)
		}
		if ansi.StringWidth(line) > ws[i]-4 { // a tile never cuts its words: a line that does not fit is left out
			line = ""
		}
		if ansi.StringWidth(t.value) > ws[i]-4 || ansi.StringWidth(t.label) > ws[i]-4 {
			return nil
		}
		row = append(row, s.Panel("", "", []string{o.Muted.Render(t.label), o.Title.Render(t.value), line}, ws[i], factsH))
	}
	return s.Columns(gutter, ws, row...)
}

// tileRows are TILES side by side W wide, all the same width with even gaps: four to a row where each is at least
// MINW wide, else two. It is empty when not even two fit. Inside a panel, where the grid's facts band is not.
func tileRows(s style.Styles, tiles []tile, w, minW int) []string {
	// a tile never cuts its words: fewer to a row until each has room for its longest line
	need := minW
	for _, t := range tiles {
		need = max(need, 4+ansi.StringWidth(t.label), 4+ansi.StringWidth(t.value), 4+ansi.StringWidth(t.status)+2)
	}
	n := len(tiles)
	for n > 1 && (w-2*(n-1))/n < need {
		n /= 2
	}
	if n < 2 && len(tiles) > 1 {
		return nil
	}
	ws := style.Ratio(w, 2, slicesRepeat(1, n)...)
	var out []string
	for i := 0; i < len(tiles); i += n {
		var row [][]string
		for j := 0; j < n && i+j < len(tiles); j++ {
			t := tiles[i+j]
			row = append(row, s.Tile(t.label, t.value, t.status, t.mark, ws[j]))
		}
		if i > 0 {
			out = append(out, "")
		}
		out = append(out, s.Columns(2, ws[:len(row)], row...)...)
	}
	return out
}

// next is the next band: the step's one action, the accent's key and its words, and one line on what follows. Where
// the action erases something it is framed, the frame running from the warning's colour to the error's.
type next struct {
	does, then string
	erases     bool
	blocked    string // why there is no action yet, said in its place
}

// there reports a next band to draw.
func (n next) there() bool { return n.does != "" || n.blocked != "" }

func (n next) band(s style.Styles, w int) []string {
	if n.does == "" {
		return []string{"", s.Error.Render(s.Glyphs.Cross+" ") + s.Base.Render(n.blocked), ""}
	}
	act := s.Action.Render(" enter ") + s.Title.Render("  "+n.does)
	then := s.Muted.Render(n.then)
	if !n.erases {
		row := act
		if n.then != "" && ansi.StringWidth(act)+3+ansi.StringWidth(n.then) <= w {
			row += "   " + then
		}
		return []string{"", row, ""}
	}
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2)
	if !s.NoColor {
		amber, red := lipgloss.Color(s.Tokens.Warning), lipgloss.Color(s.Tokens.Error)
		st = st.BorderForegroundBlend(amber, red, amber).BorderBackground(lipgloss.Color(s.Tokens.BG))
	}
	box := strings.Split(st.Render(act), "\n")
	if n.then != "" && ansi.StringWidth(box[1])+3+ansi.StringWidth(n.then) <= w {
		box[1] += "   " + then
	}
	return box
}

func slicesRepeat(v, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// words is TEXT in ST wrapped to at most W cells, without a last line of one word alone: the lines are made a little
// shorter until the last has company.
func words(text string, w int, st lipgloss.Style) []string {
	w = min(w, prose)
	lines := wrap(text, w)
	for n := w - 1; n >= w*3/4 && len(lines) > 1 && !strings.Contains(strings.TrimSpace(lines[len(lines)-1]), " "); n-- {
		lines = wrap(text, n)
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = st.Render(l)
	}
	return out
}

// column stacks a page's bands, one blank row between two that are there, in exactly H rows: the work band, which is
// sized for the rows the others leave, reaches the next one.
func column(h int, parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, p...)
	}
	for len(out) < h {
		out = append(out, "")
	}
	return out[:h]
}
