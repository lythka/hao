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

// stack is the job as a sandwich of its layers, the first at the bottom: a brick for each, in its source's colour, that fills as
// the layer is made. It keeps only how far each brick is drawn: what it draws is the board's.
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

const (
	markW  = 4 // the cursor and the state's mark, before a brick, as in a list
	valueW = 7 // how far it is, after it
	brickH = 7 // the most rows of one
)

// stackH is how many rows N bricks take of H: all the same, to half a row when they are tall enough for nobody to see it.
func stackH(n, h int) (rows, each int) {
	if n == 0 || h < n {
		return 0, 0
	}
	each = min(2*h/n, 2*brickH)
	if each < 6 {
		each -= each % 2
	}
	return (n*each + 1) / 2, each
}

// brick is a layer as it is drawn: its words, how many of its cells are filled, and its colours.
type brick struct {
	view                       work.LayerView
	text                       string
	have                       int
	fill, onFill, rest, onRest string
}

// render draws LAYERS in W by H cells, with the cursor at AT (-1: not in the stack). No Charm part draws words on a bar.
func (s *stack) render(l *look, layers []work.LayerView, w, h, at int, spin string, now time.Time) []string {
	n := len(layers)
	h, each := stackH(n, h) // in halves of a row: a brick and, when it has two rows or more, half a row to the next one
	if h == 0 {
		return nil
	}
	gap := 1
	if each < 4 {
		gap = 0
	}
	bw := w - markW - valueW
	out := make([]string, h)
	for i := range layers {
		k := n - 1 - i // the last layer is on top
		v := layers[k]
		part := v.Fraction
		if p := s.fill[v.ID]; p != nil {
			part = p.pos
		}
		b := brick{view: v, have: int(part * float64(bw))}
		b.fill, b.onFill, b.rest, b.onRest = l.theme.Brick(int(v.Source), gap == 0 && k > 0 && layers[k-1].Source == v.Source) // two of a colour are still two
		source := v.Source.String()
		if v.Source == work.Tools {
			source = ""
		}
		b.text = " " + cell(l.s.Glyphs, v.Name, bw-2-ansi.StringWidth(source), false) + source + " "

		from, to := i*each, (i+1)*each-gap
		if i == n-1 {
			to = 2 * h // the lowest one stands on the column's last row
		}
		first, last := (from+1)/2, to/2-1 // its whole rows
		words := (first + last) / 2
		side := func(y int, row string) {
			if y != words {
				out[y] = strings.Repeat(" ", markW) + row
				return
			}
			focus := " "
			if k == at {
				focus = l.s.Focus.Render(l.s.Glyphs.Focus)
			}
			out[y] = focus + " " + stateMark(l, v.State, len(v.Running) == 0 || counted(v.Running), spin) + " " + row + value(l, v, now)
		}
		if l.s.NoColor || l.s.Glyphs.Tier < style.TierUnicode { // the words, and a bar under them where there is room
			words = first
			side(first, b.text)
			if last > first {
				side(first+1, " "+strings.Repeat(l.s.Glyphs.Fill, b.have*(bw-2)/bw)+strings.Repeat(l.s.Glyphs.Empty, bw-2-b.have*(bw-2)/bw))
			}
			continue
		}
		for y := first; y <= last; y++ {
			text := strings.Repeat(" ", bw)
			if y == words {
				text = b.text
			}
			side(y, paint(b, text, bw, k == at || v.State == work.Running))
		}
		if from%2 == 1 { // its first half is the lower half of a row
			side(from/2, half(b, "▄", bw))
		}
		if to%2 == 1 {
			side(to/2, half(b, "▀", bw))
		}
	}
	return out
}

// paint is a whole row of B: TEXT, dark on what is there and light on what is not.
func paint(b brick, text string, w int, bold bool) string {
	at := func(fg, bg string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(fg)).Background(lipgloss.Color(bg)).Bold(bold)
	}
	return at(b.onFill, b.fill).Render(ansi.Cut(text, 0, b.have)) + at(b.onRest, b.rest).Render(ansi.Cut(text, b.have, w))
}

// half is half a row of B.
func half(b brick, glyph string, w int) string {
	at := func(fg string, n int) string {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(fg)).Render(strings.Repeat(glyph, n))
	}
	return at(b.fill, b.have) + at(b.rest, w-b.have)
}

func counted(steps []work.StepView) bool {
	for _, s := range steps {
		if s.Counted() {
			return true
		}
	}
	return false
}

// stateMark is a state in one cell, the same in every list.
func stateMark(l *look, st work.State, counted bool, spin string) string {
	s, g := l.s, l.s.Glyphs
	switch st {
	case work.Running:
		if counted {
			return s.Focus.Render(g.Run)
		}
		return spin
	case work.Paused:
		return s.Warning.Render(g.Pause)
	case work.Done, work.Kept:
		return s.Success.Render(g.Check)
	case work.Failed:
		return s.Error.Render(g.Cross)
	case work.Stopped:
		return s.Warning.Render(g.Warn)
	}
	return s.Muted.Render(g.Pending)
}

// value is how far a layer is, in VALUEW cells.
func value(l *look, v work.LayerView, now time.Time) string {
	text := ""
	switch {
	case v.State == work.Running && counted(v.Running):
		text = percent(v.Fraction)
	case v.State == work.Running:
		text = brief(now.Sub(v.Running[0].Start))
	case v.State == work.Paused:
		text = percent(v.Fraction)
	}
	return l.s.Base.Render(cell(l.s.Glyphs, text, valueW, true))
}

// brief is a length of time where there is little room: seconds, then only minutes.
func brief(d time.Duration) string {
	switch {
	case d < time.Minute:
		return span(d)
	case d >= time.Hour:
		return fmt.Sprintf("%.1f h", d.Hours())
	}
	return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
}
