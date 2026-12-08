package app

import (
	"charm.land/lipgloss/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// On returns a copy of the context whose styles draw on the raised surface: lines for a panel are built with it, so
// every cell of the panel carries the panel's fill.
func (c *Ctx) On() *Ctx {
	cc := *c
	cc.S = c.S.OnSurface()
	return &cc
}

// Panel is a filled block on the raised surface (style.Styles.Panel); LINES are built with c.On() styles.
func Panel(c *Ctx, title, meta string, lines []string, w, h int) []string {
	return c.S.Panel(title, meta, lines, w, h)
}

// Tile is a small panel for one fact (style.Styles.Tile); STATE names its mark, "" for none.
func Tile(c *Ctx, label, value, status, state string, w int) []string {
	mark := ""
	if state != "" {
		mark = c.On().S.Mark(engine.ParseState(state))
	}
	return c.S.Tile(label, value, status, mark, w)
}

// Columns sets blocks side by side with GAP canvas columns between them (style.Styles.Columns).
func Columns(c *Ctx, gap int, widths []int, blocks ...[]string) []string {
	return c.S.Columns(gap, widths, blocks...)
}

// Split divides W into N equal widths with GAP between them.
func Split(w, n, gap int) []int {
	if n <= 0 {
		return nil
	}
	weights := make([]int, n)
	for i := range weights {
		weights[i] = 1
	}
	return style.Ratio(w, gap, weights...)
}

// Ratio divides W in proportion to the weights (style.Ratio).
func Ratio(w, gap int, weights ...int) []int { return style.Ratio(w, gap, weights...) }

// Grid is rows as a borderless Lip Gloss table (style.Grid).
func Grid(rows [][]string, w int, cols ...lipgloss.Style) []string {
	return style.Grid(rows, w, cols...)
}
