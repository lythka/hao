package style

import (
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/charmbracelet/x/ansi"
)

// Panel is a filled block on the raised surface (the house style: depth from the fill, not a border): a bold title
// with optional meta at the right, the lines, one row of padding above and below, two columns each side. LINES are
// built with s.OnSurface(). The result is exactly w wide, and h tall when h > 0.
func (s Styles) Panel(title, meta string, lines []string, w, h int) []string {
	o := s.OnSurface()
	inner := max(1, w-4)
	var body []string
	if title != "" || meta != "" {
		head := o.Title.Render(title)
		if gap := inner - lipgloss.Width(title); meta != "" && gap-lipgloss.Width(meta) >= 2 {
			head += o.Muted.Width(gap).Align(lipgloss.Right).Render(meta)
		}
		body = append(body, head)
	}
	for _, l := range lines {
		body = append(body, ansi.Truncate(l, inner, s.Glyphs.Ellipsis))
	}
	st := lipgloss.NewStyle().Padding(1, 2).Width(w).MaxWidth(w)
	if h > 0 {
		st = st.Height(h).MaxHeight(h)
	}
	out := st.Render(strings.Join(body, "\n"))
	return strings.Split(s.Ground(out, w, lipgloss.Height(out), s.Tokens.Surface), "\n")
}

// Tile is a small panel for one fact: a label, the value in bold, and a status line, after its mark when one is
// given (s.OnSurface().Mark).
func (s Styles) Tile(label, value, status, mark string, w int) []string {
	o := s.OnSurface()
	line := o.Muted.Render(status)
	if mark != "" {
		line = mark + o.Base.Render(" "+status)
	}
	return s.Panel("", "", []string{o.Muted.Render(label), o.Title.Render(value), line}, w, 0)
}

// Columns sets blocks side by side with GAP canvas columns between them, each widths[i] wide (Lip Gloss
// JoinHorizontal), every cell on the canvas.
func (s Styles) Columns(gap int, widths []int, blocks ...[]string) []string {
	var parts []string
	for i, b := range blocks {
		if i > 0 {
			parts = append(parts, strings.Repeat(" ", gap))
		}
		parts = append(parts, lipgloss.NewStyle().Width(widths[i]).MaxWidth(widths[i]).Render(strings.Join(b, "\n")))
	}
	out := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	return strings.Split(s.Ground(out, lipgloss.Width(out), lipgloss.Height(out), s.Tokens.BG), "\n")
}

// Ratio divides W in proportion to the weights with GAP between (Ultraviolet's layout solver, Fill constraints).
func Ratio(w, gap int, weights ...int) []int {
	cons := make([]layout.Constraint, len(weights))
	for i, x := range weights {
		cons[i] = layout.Fill(x)
	}
	rects := layout.Horizontal(cons...).WithSpacing(gap).Split(uv.Rect(0, 0, w, 1))
	out := make([]int, len(rects))
	for i, r := range rects {
		out[i] = r.Dx()
	}
	return out
}

// Grid is rows as a borderless Lip Gloss table w wide: cols[i] styles column i; the last column takes the rest and
// wraps.
func Grid(rows [][]string, w int, cols ...lipgloss.Style) []string {
	if len(rows) == 0 {
		return nil
	}
	t := table.New().Border(lipgloss.HiddenBorder()).BorderTop(false).BorderBottom(false).BorderLeft(false).
		BorderRight(false).BorderHeader(false).BorderColumn(false).Width(w).Wrap(true).Rows(rows...).
		StyleFunc(func(_, col int) lipgloss.Style {
			if col < len(cols) {
				return cols[col]
			}
			return lipgloss.NewStyle()
		})
	return strings.Split(t.Render(), "\n")
}
