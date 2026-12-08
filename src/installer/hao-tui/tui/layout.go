package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// The smallest window every screen fits whole.
const minW, minH = 80, 24

const (
	top      = 2   // the header and the sources' line
	menuW    = 22  // the menu at the left
	sideFrom = 100 // columns of the window from which it is there; under that the pages are in the header
	pairFrom = 100 // columns of the page from which it has two
	gutter   = 3   // between those two
	prose    = 100 // the widest a paragraph is set
)

// layout is where things are, from the window's size alone. Everything fills the window.
type layout struct {
	fits        bool
	side        bool // the menu is a column at the left
	x, w, h     int  // the page: its first column and its size
	left, right int  // its two columns: what a person chooses, and what that is; right is 0 when there is only one
}

func newLayout(w, h int) layout {
	l := layout{fits: w >= minW && h >= minH, side: w >= sideFrom, x: 2, h: h - top - 1}
	if l.side {
		l.x = menuW + 3
	}
	l.w = w - l.x - 2
	l.left = l.w
	if l.w >= pairFrom {
		ws := style.Ratio(l.w, gutter, 5, 4)
		l.left, l.right = ws[0], ws[1]
	}
	return l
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
