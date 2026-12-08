package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// stack is the job as a sandwich of its layers, the first at the bottom. It keeps only how far each brick is drawn: what
// it draws is the board's.
type stack struct{ fill map[work.LayerID]*spring }

// set aims every brick at its layer's fraction.
func (s *stack) set(layers []work.LayerView, motion bool) {
	if s.fill == nil {
		s.fill = map[work.LayerID]*spring{}
	}
	for _, l := range layers {
		p := s.fill[l.ID]
		if p == nil {
			p = newSpring(0)
			s.fill[l.ID] = p
		}
		p.aim(l.Fraction, motion)
	}
}

func (s *stack) moving() bool {
	for _, p := range s.fill {
		if p.moving() {
			return true
		}
	}
	return false
}

func (s *stack) step() {
	for _, p := range s.fill {
		p.step()
	}
}

// stackSize is how a stack is drawn: bricks W cells wide and ROWS tall, with room for words beside them.
type stackSize struct{ w, rows, beside int }

const (
	markW  = 2  // the state's mark, before the brick
	stateW = 14 // the short state, after it: "19 of 21 parts"
	wordsW = 54 // a line of words beside a brick
)

// sizeStack fits N layers into W by H cells.
func sizeStack(n, w, h int) stackSize {
	z := stackSize{rows: min(4, max(1, h/max(1, n)))}
	if room := w - markW - 2; z.rows >= 2 && room-44 >= wordsW {
		z.w = min(66, max(44, room-66)) // 66: the longest file's name in one line
		z.beside = min(76, room-z.w)
		return z
	}
	z.w = min(76, w-markW-2-stateW)
	return z
}

// height is the stack's rows for N layers. The last half row of tall bricks is the gap under them.
func (z stackSize) height(n int) int { return n * z.rows }

// render draws LAYERS. WORDS gives the lines beside a layer; without room for them each brick has its short state.
func (s *stack) render(l *look, layers []work.LayerView, z stackSize, spin string, words func(work.LayerView) []string) []string {
	var out []string
	for i := len(layers) - 1; i >= 0; i-- {
		v := layers[i]
		shade := z.rows == 1 && i > 0 && layers[i-1].Source == v.Source
		at := v.Fraction
		if p := s.fill[v.ID]; p != nil {
			at = p.pos
		}
		rows := brick(l, v, at, z, shade)
		beside := words(v)
		for r, row := range rows {
			mark := "  "
			if r == labelRow(z.rows) {
				mark = layerMark(l, v, spin) + " "
			}
			if n := r - labelRow(z.rows); n >= 0 && n < len(beside) {
				row += "  " + beside[n]
			}
			out = append(out, mark+row)
		}
	}
	return out
}

func labelRow(rows int) int { return max(0, (rows-1)/2) }

// layerMark is the layer's state in one cell, readable without colour.
func layerMark(l *look, v work.LayerView, spin string) string {
	g := l.s.Glyphs
	switch v.State {
	case work.Running:
		for _, st := range v.Running {
			if st.Counted() {
				return l.s.Focus.Render(g.Expand)
			}
		}
		return spin
	case work.Done, work.Kept:
		return l.s.Success.Render(g.Check)
	case work.Failed:
		return l.s.Error.Render(g.Cross)
	case work.Stopped:
		return l.s.Warning.Render(g.Warn)
	}
	return " "
}

// brick is one layer, AT of it filled.
func brick(l *look, v work.LayerView, at float64, z stackSize, shade bool) []string {
	fill, onFill, rest, onRest := l.theme.Brick(sourceIndex(v.Source), shade)
	source := ""
	if v.Source != work.Tools {
		source = v.Source.String()
	}
	label := " " + v.Name + strings.Repeat(" ", max(1, z.w-ansi.StringWidth(v.Name)-ansi.StringWidth(source)-2)) + source + " "
	label = ansi.Truncate(label, z.w, "")
	blank := strings.Repeat(" ", z.w)
	eighths := int(at*float64(z.w*8) + 0.5)
	if at < 1 {
		eighths = min(eighths, z.w*8-1) // full only when it is
	}
	full, part := eighths/8, eighths%8

	plain := l.s.NoColor || l.s.Glyphs.Tier < style.TierUnicode
	row := func(text string) string {
		cells := []rune(text)
		if plain {
			return plainRow(l, cells, full)
		}
		have := lipgloss.NewStyle().Background(lipgloss.Color(fill)).Foreground(lipgloss.Color(onFill)).Bold(true)
		miss := lipgloss.NewStyle().Background(lipgloss.Color(rest)).Foreground(lipgloss.Color(onRest))
		edge := miss
		if part >= 4 {
			edge = have
		}
		if part > 0 && full < len(cells) && cells[full] == ' ' { // a letter at the edge stays a letter
			cells[full] = []rune("▏▎▍▌▋▊▉")[part-1]
			edge = lipgloss.NewStyle().Background(lipgloss.Color(rest)).Foreground(lipgloss.Color(fill))
		}
		ranges := []lipgloss.Range{lipgloss.NewRange(0, full, have)}
		if full < z.w {
			ranges = append(ranges, lipgloss.NewRange(full, full+1, edge), lipgloss.NewRange(full+1, z.w, miss))
		}
		return lipgloss.StyleRanges(string(cells), ranges...)
	}
	if z.rows == 1 {
		return []string{row(label)}
	}
	if plain { // without colour a taller brick says nothing more: its one row, with space around it
		out := make([]string, z.rows)
		for r := range out {
			out[r] = blank
		}
		out[labelRow(z.rows)] = row(label)
		return out
	}
	out := make([]string, z.rows)
	for r := range out {
		switch r {
		case labelRow(z.rows):
			out[r] = row(label)
		case z.rows - 1: // the lower half row is the gap
			out[r] = halfRow(l, z.w, (eighths+4)/8, fill, rest)
		default:
			out[r] = row(blank)
		}
	}
	return out
}

// halfRow is the brick's last row: its colour in the upper half, the canvas in the lower.
func halfRow(l *look, w, full int, fill, rest string) string {
	on := func(c string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Background(lipgloss.Color(l.s.Tokens.BG))
	}
	return on(fill).Render(strings.Repeat("▀", full)) + on(rest).Render(strings.Repeat("▀", w-full))
}

// plainRow is a row without colour: blocks for what is there, dots for what is not, and the words between them.
func plainRow(l *look, cells []rune, full int) string {
	have, miss := '█', '·'
	if l.s.Glyphs.Tier < style.TierUnicode {
		have, miss = '#', '-'
	}
	for i, r := range cells {
		lone := r == ' ' && (i == 0 || cells[i-1] == ' ' || cells[i-1] == have || cells[i-1] == miss) && (i == len(cells)-1 || cells[i+1] == ' ')
		if !lone {
			continue
		}
		cells[i] = miss
		if i < full {
			cells[i] = have
		}
	}
	return string(cells)
}

func sourceIndex(s work.Source) int {
	if s > work.Hao {
		return -1
	}
	return int(s) // the theme's origins are in the same order
}

// state is the layer in two or three words, for the column after a brick.
func state(b *work.Board, v work.LayerView, now time.Time) string {
	switch v.State {
	case work.Running:
		for _, st := range v.Running {
			if st.Counted() {
				return fmt.Sprintf("%d%%", int(v.Fraction*100))
			}
		}
		return span(now.Sub(v.Running[0].Start))
	case work.Done:
		return "done"
	case work.Kept:
		return "already here"
	case work.Failed:
		return "failed here"
	case work.Stopped:
		return "stopped"
	}
	if ready, all := parts(b, v.ID); ready > 0 {
		return fmt.Sprintf("%d of %d parts", ready, all)
	}
	return ""
}

// parts counts a layer's finished steps.
func parts(b *work.Board, id work.LayerID) (ready, all int) {
	for _, s := range b.Steps(id) {
		all++
		if s.State.OK() {
			ready++
		}
	}
	return ready, all
}

// took is how long a layer's steps ran, together.
func took(b *work.Board, id work.LayerID) (d time.Duration) {
	for _, s := range b.Steps(id) {
		if s.State == work.Done {
			d += s.End.Sub(s.Start)
		}
	}
	return d
}
