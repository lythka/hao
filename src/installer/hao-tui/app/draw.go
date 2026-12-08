package app

import (
	"os"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// fit cuts or fills one styled line to exactly w cells, on the given ground.
func fit(line string, w int, ground lipgloss.Style) string {
	if w <= 0 {
		return ""
	}
	n := ansi.StringWidth(line)
	switch {
	case n > w:
		return ansi.Truncate(line, w, "…")
	case n < w:
		return line + ground.Render(strings.Repeat(" ", w-n))
	}
	return line
}

// box makes LINES exactly w×h: each fitted, short blocks filled with blank rows, long ones cut.
func box(lines []string, w, h int, ground lipgloss.Style) []string {
	out := make([]string, h)
	blank := ground.Render(strings.Repeat(" ", max(0, w)))
	for i := range out {
		if i < len(lines) {
			out[i] = fit(lines[i], w, ground)
		} else {
			out[i] = blank
		}
	}
	return out
}

// wrap word-wraps plain TEXT to w (a Lip Gloss width) and styles each line.
func wrap(text string, w int, st lipgloss.Style) []string {
	return strings.Split(st.Width(max(8, w)).Render(text), "\n")
}

// label pads a muted label to n cells.
func label(s style.Styles, text string, n int) string {
	return s.Muted.Render(text + strings.Repeat(" ", max(0, n-ansi.StringWidth(text))))
}

// rule is a horizontal rule with an optional muted title: "── Title ─────".
func rule(s style.Styles, title string, w int) string {
	if title == "" {
		return s.Separator.Render(strings.Repeat(s.Glyphs.Rule, w))
	}
	head := s.Separator.Render(strings.Repeat(s.Glyphs.Rule, 2)) + s.Muted.Render(" "+title+" ")
	return head + s.Separator.Render(strings.Repeat(s.Glyphs.Rule, max(0, w-ansi.StringWidth(title)-4)))
}

// ink is a foreground colour on the current ground (the canvas, or a panel's fill under c.On()).
func ink(c *Ctx, fg string) lipgloss.Style {
	if c.NoColor {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(fg)).Background(lipgloss.Color(c.S.Tokens.BG))
}

func userHome() (string, error) { return os.UserHomeDir() }

// glyph is a state's one-cell mark (style.Styles.Mark), readable without colour.
func glyph(s style.Styles, st engine.State) string { return s.Mark(st) }
