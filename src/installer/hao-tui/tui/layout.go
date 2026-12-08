package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The smallest window every screen fits whole.
const minW, minH = 80, 24

const (
	maxFrame = 168 // a wider window gets a margin on both sides
	menuW    = 22
	sideFrom = 100 // columns from which the menu is at the left
)

// layout is where things are, from the window's size alone.
type layout struct {
	fits    bool
	side    bool // the menu is a column at the left
	x       int  // the frame's margin
	frame   int  // its width
	w, h    int  // the page's region
	footerY int
}

// newLayout: a header row, a blank row, the page, a row for the notice and a row for the keys. Two columns stay free at
// each side.
func newLayout(w, h int) layout {
	l := layout{fits: w >= minW && h >= minH, side: w >= sideFrom, frame: min(w, maxFrame), footerY: h - 1}
	l.x = (w - l.frame) / 2
	l.w, l.h = l.frame-4, h-4
	if l.side {
		l.w -= menuW
	}
	return l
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

// columns sets ROWS in columns as wide as they need, two or three cells apart. The last one wraps at W.
func columns(rows [][]string, w int, styles ...lipgloss.Style) []string {
	var widths []int
	for _, r := range rows {
		for i, c := range r[:len(r)-1] {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], ansi.StringWidth(c)+3)
		}
	}
	var out []string
	for _, r := range rows {
		head, blank := "", 0
		for i, c := range r[:len(r)-1] {
			head += styles[i].Render(c + strings.Repeat(" ", widths[i]-ansi.StringWidth(c)))
			blank += widths[i]
		}
		for _, t := range wrap(r[len(r)-1], w-blank) {
			out = append(out, head+styles[len(r)-1].Render(t))
			head = strings.Repeat(" ", blank)
		}
	}
	return out
}

// facts are labels and values.
func facts(s style.Styles, rows [][]string, w int) []string { return columns(rows, w, s.Muted, s.Base) }

// stateStyle is the colour of a layer's short state.
func stateStyle(l *look, v work.LayerView) lipgloss.Style {
	switch v.State {
	case work.Running:
		return l.s.Title
	case work.Failed:
		return l.s.Error
	case work.Stopped:
		return l.s.Warning
	}
	return l.s.Muted
}
