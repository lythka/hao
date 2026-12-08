package tui

import (
	"image/color"

	"charm.land/bubbles/v2/progress"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// bar is a thin Bubbles progress bar W cells wide, FRAC of it filled; COLOUR gives the colour at a place from 0 to 1.
func bar(l *look, w int, frac float64, colour func(at float64) string) string {
	full, empty := '━', '━'
	switch {
	case l.s.Glyphs.Tier < style.TierUnicode:
		full, empty = '=', '-'
	case l.s.NoColor:
		empty = '─'
	}
	return fill(l, w, frac, full, empty, l.s.Tokens.Border, colour)
}

// fill is a Bubbles progress bar of the characters FULL and EMPTY. It is full only when FRAC is 1.
func fill(l *look, w int, frac float64, full, empty rune, rest string, colour func(at float64) string) string {
	p := progress.New(progress.WithWidth(w), progress.WithoutPercentage(), progress.WithFillCharacters(full, empty),
		progress.WithColorFunc(func(_, at float64) color.Color { return lipgloss.Color(colour(at)) }))
	p.EmptyColor = lipgloss.Color(rest)
	if frac < 1 {
		frac = min(frac, float64(w-1)/float64(w))
	}
	out := p.ViewAs(frac)
	if l.s.NoColor {
		return ansi.Strip(out)
	}
	return out
}

// sources is the line in the colours of the four sources: the splash's, and the one under the header. While a job runs it
// is how far the whole job is, on every page.
func sources(l *look, w int, frac float64) string {
	return bar(l, w, frac, func(at float64) string {
		return l.theme.Origins[min(len(l.theme.Origins)-1, int(at*float64(len(l.theme.Origins))))]
	})
}

// source is the colour of one of them, or of hao's own tools.
func source(l *look, i int) func(float64) string {
	fill, _, _, _ := l.theme.Brick(i, false)
	return func(float64) string { return fill }
}
