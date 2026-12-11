package style

import (
	"image/color"
	"strings"

	"charm.land/bubbles/v2/progress"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
)

// Ground draws styled text into a w×h Ultraviolet cell buffer and gives every cell without a background the
// colour bg: library components (lists, tables, help, progress bars) leave gaps unstyled, and a nested reset drops
// a fill mid-line. The result is exactly w×h. With no colour it only fits the text.
func (s Styles) Ground(str string, w, h int, bg string) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	buf := uv.NewScreenBuffer(w, h)
	uv.NewStyledString(str).Draw(buf, buf.Bounds())
	if !s.NoColor && bg != "" {
		ground := lipgloss.Color(bg)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				if cell := buf.CellAt(x, y); cell != nil && cell.Width > 0 && cell.Style.Bg == nil {
					cell.Style.Bg = ground
				}
			}
		}
	}
	return buf.Render()
}

// Dim is a W by H screen STR with every colour most of the way to the canvas: what is behind a dialog stays where it is and
// does not ask to be read.
func (s Styles) Dim(str string, w, h int) string {
	buf := uv.NewScreenBuffer(w, h)
	uv.NewStyledString(str).Draw(buf, buf.Bounds())
	ground, known := lipgloss.Color(s.Tokens.BG), map[color.Color]color.Color{}
	faint := func(c color.Color) color.Color {
		if c == nil {
			return nil
		}
		if _, ok := known[c]; !ok {
			known[c] = lipgloss.Blend1D(11, c, ground)[8]
		}
		return known[c]
	}
	for y := range h {
		for x := range w {
			if cell := buf.CellAt(x, y); cell != nil && cell.Width > 0 {
				cell.Style.Fg, cell.Style.Bg, cell.Style.Attrs = faint(cell.Style.Fg), faint(cell.Style.Bg), 0
			}
		}
	}
	return buf.Render()
}

// GroundLine is Ground for one row on the canvas.
func (s Styles) GroundLine(str string, w int) string {
	return strings.TrimSuffix(s.Ground(str, w, 1, s.Tokens.BG), "\n")
}

// Bar is a Bubbles progress bar w cells wide at frac: the fill blends through colors, the rest is the empty colour,
// every cell on ground bg. Without colour or Unicode it is the tier's fill and empty glyphs.
func (s Styles) Bar(w int, frac float64, empty, bg string, colors ...string) string {
	if w <= 0 {
		return ""
	}
	full, rest := '━', '━'
	if s.NoColor || s.Glyphs.Tier < TierUnicode {
		full, rest = []rune(s.Glyphs.Fill)[0], []rune(s.Glyphs.Empty)[0]
	}
	var cols []color.Color
	for _, c := range colors {
		cols = append(cols, lipgloss.Color(c))
	}
	p := progress.New(progress.WithWidth(w), progress.WithoutPercentage(), progress.WithFillCharacters(full, rest), progress.WithColors(cols...))
	p.EmptyColor = lipgloss.Color(empty)
	if s.NoColor {
		p = progress.New(progress.WithWidth(w), progress.WithoutPercentage(), progress.WithFillCharacters(full, rest))
		p.FullColor, p.EmptyColor = nil, nil
	}
	return strings.TrimSuffix(s.Ground(p.ViewAs(frac), w, 1, bg), "\n")
}
