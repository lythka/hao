package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The smallest window every screen fits whole.
const minW, minH = 80, 24

const (
	maxFrame = 168 // a wider window gets a margin on both sides
	menuW    = 22
	sideFrom = 100 // columns from which the menu is at the left
	pairFrom = 104 // columns of a page from which it has two
	gutter   = 4   // between those two
	airFrom  = 30  // rows from which there is a blank row over the page
)

// layout is where things are, from the window's size alone.
type layout struct {
	fits        bool
	side        bool // the menu is a column at the left
	x           int  // the frame's margin
	frame       int  // its width
	top         int  // the page's first row
	w, h        int  // the page's region
	left, right int  // its two columns: what the person does, and what is made; right is 0 when there is only one
}

// newLayout: the header and the sources' line, the page, a row for the notice and one for the keys. Two columns stay free
// at each side.
func newLayout(w, h int) layout {
	l := layout{fits: w >= minW && h >= minH, side: w >= sideFrom, frame: min(w, maxFrame), top: 2}
	if h >= airFrom {
		l.top++
	}
	l.x = (w - l.frame) / 2
	l.w, l.h = l.frame-4, h-l.top-2
	if l.side {
		l.w -= menuW
	}
	l.left = l.w
	if l.w >= pairFrom {
		l.right = min(maxStack, (l.w-gutter)/2)
		l.left = l.w - gutter - l.right
	}
	return l
}

// inner is the frame without its free columns.
func (l layout) inner() int { return l.frame - 4 }

// pageX is the page's first column in the window.
func (l layout) pageX() int { return l.x + 2 + l.inner() - l.w }

// beside sets a page's two columns next to each other.
func beside(l layout, left, right []string) []string {
	n := max(len(left), len(right))
	return joinBeside(fit(left, l.left, n, ""), right, l.left+gutter)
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
