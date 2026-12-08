package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// stack is the job as a sandwich of its layers, the first at the bottom: a block of colour for each, its name and what it is
// beside it. It keeps only how far each block is drawn: what it draws is the board's.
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

// stackSize is how a stack is drawn: blocks BLOCK cells wide and ROWS tall, and LABEL cells for the words beside them.
type stackSize struct{ block, label, rows int }

const (
	maxStack = 68
	between  = 2 // cells between a block and its words
	markW    = 2 // the state's mark, before the name
)

// sizeStack fits N layers into W by H cells. A third of the width is the blocks.
func sizeStack(n, w, h int) stackSize {
	w = min(w, maxStack)
	z := stackSize{block: w / 3, rows: min(4, max(1, h/max(1, n)))}
	z.label = w - z.block - between - markW
	return z
}

// render draws LAYERS, the first at the bottom. MUCH is the one thing about a layer that changes: a size, a percentage, a time.
func (s *stack) render(l *look, layers []work.LayerView, z stackSize, spin string, much func(work.LayerView) string) []string {
	var out []string
	for i := len(layers) - 1; i >= 0; i-- {
		v := layers[i]
		at := v.Fraction
		if p := s.fill[v.ID]; p != nil {
			at = p.pos
		}
		shade := z.rows == 1 && i > 0 && layers[i-1].Source == v.Source // two of a colour are still two
		name, value := l.s.Base, l.s.Muted
		if v.State != work.Waiting {
			name = l.s.Title
		}
		switch v.State {
		case work.Running:
			value = l.s.Title
		case work.Failed:
			value = l.s.Error
		case work.Stopped:
			value = l.s.Warning
		}
		words := []string{layerMark(l, v, spin) + " " + spread(name.Render(l.s.Glyphs.Truncate(v.Name, z.label)), value.Render(much(v)), z.label)}
		if z.rows > 1 {
			words = append(words, strings.Repeat(" ", markW)+l.s.Muted.Render(l.s.Glyphs.Truncate(v.Holds, z.label)))
		}
		for r, row := range block(l, v, at, z, shade) {
			if r < len(words) {
				row += strings.Repeat(" ", between) + words[r]
			}
			out = append(out, row)
		}
	}
	return out
}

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

// block is one layer's colour, AT of it filled: a Bubbles progress bar for each of its rows. The lower half of the last one is
// the gap to the next layer.
func block(l *look, v work.LayerView, at float64, z stackSize, shade bool) []string {
	have, _, rest, _ := l.theme.Brick(sourceIndex(v.Source), shade)
	colour := func(float64) string { return have }
	full, empty, half := '█', '█', true
	switch {
	case l.s.Glyphs.Tier < style.TierUnicode:
		full, empty, half = '#', '-', false
	case l.s.NoColor:
		empty, half = '░', false
	}
	row := fill(l, z.block, at, full, empty, rest, colour)
	out := make([]string, z.rows)
	for r := range out {
		out[r] = row
	}
	if z.rows > 1 {
		out[z.rows-1] = strings.Repeat(" ", z.block)
		if half {
			out[z.rows-1] = fill(l, z.block, at, '▀', '▀', rest, colour)
		}
	}
	return out
}

func sourceIndex(s work.Source) int {
	if s > work.Hao {
		return -1
	}
	return int(s) // the theme's origins are in the same order
}

// much is a layer of a job in one short word: how far it is, or how it went.
func much(b *work.Board, now time.Time) func(work.LayerView) string {
	return func(v work.LayerView) string {
		switch v.State {
		case work.Running:
			for _, s := range v.Running {
				if s.Counted() {
					return fmt.Sprintf("%d%%", int(v.Fraction*100))
				}
			}
			return brief(now.Sub(v.Running[0].Start))
		case work.Done:
			if d := took(b, v.ID); d >= time.Second {
				return brief(d)
			}
			return "done"
		case work.Kept:
			return "here"
		case work.Failed:
			return "failed"
		case work.Stopped:
			return "stopped"
		}
		return ""
	}
}

// brief is a length of time where there is little room: seconds, then only minutes.
func brief(d time.Duration) string {
	if d < time.Minute || d >= time.Hour {
		return span(d)
	}
	return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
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
