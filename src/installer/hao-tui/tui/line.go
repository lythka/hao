package tui

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/bubbles/v2/progress"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// fill is a Bubbles progress bar of the characters FULL and EMPTY, W cells wide. It is full only when FRAC is 1.
func fill(l *look, w int, frac float64, full, empty rune, colours ...string) string {
	if w < 1 {
		return ""
	}
	cols := make([]color.Color, len(colours))
	for i, c := range colours {
		cols[i] = lipgloss.Color(c)
	}
	p := progress.New(progress.WithWidth(w), progress.WithoutPercentage(), progress.WithFillCharacters(full, empty), progress.WithColors(cols...))
	p.EmptyColor = lipgloss.Color(l.s.Tokens.Border)
	if frac < 1 {
		frac = min(frac, float64(w-1)/float64(w))
	}
	out := p.ViewAs(max(0, frac))
	if l.s.NoColor {
		return ansi.Strip(out)
	}
	return out
}

// gauge is the app's large bar, with its percentage. It is neutral, the text's colour: a colour on a bar is a source's,
// and the whole job is no one source.
func gauge(l *look, w int, frac float64) string {
	full, empty := []rune(l.s.Glyphs.Fill)[0], []rune(l.s.Glyphs.Empty)[0]
	return fill(l, w-6, frac, full, empty, l.s.Tokens.Text) + l.s.Base.Render(cell(l.s.Glyphs, percent(frac), 6, true))
}

// thin is the bar of one thing in a list, in the colour of its source.
func thin(l *look, w int, frac float64, colour string) string {
	full, empty := '━', '━'
	switch {
	case l.s.Glyphs.Tier < style.TierUnicode:
		full, empty = '=', '-'
	case l.s.NoColor:
		empty = '·'
	}
	return fill(l, w, frac, full, empty, colour)
}

// percent is whole, and 100% only at the end.
func percent(frac float64) string { return fmt.Sprintf("%d%%", int(frac*100)) }

// rule is the four sources' strip, W cells, drawn as far as FRAC: the line under the header, under the wordmark, and the
// mark at the menu's foot. It is the brand's legend of the four, and the one place their colours stand without a name
// beside them; everywhere else a source's colour is on its own layers and bar, named.
func rule(l *look, w int, frac float64, glyph string) string {
	if l.s.Glyphs.Tier < style.TierUnicode {
		glyph = "-"
	}
	n := int(frac*float64(w) + 0.5)
	var b strings.Builder
	for i, o := range l.theme.Origins {
		from, to := i*w/4, min(n, (i+1)*w/4)
		if to > from {
			b.WriteString(ink(l, o).Render(strings.Repeat(glyph, to-from)))
		}
	}
	return b.String() + strings.Repeat(" ", w-n)
}

// legend is the four sources, each its colour's swatch and its name, as far as FRAC of them.
func legend(l *look, frac float64) string {
	var parts []string
	for i, n := range engine.OriginNames[:len(l.theme.Origins)] {
		if float64(i) >= frac*float64(len(l.theme.Origins)) {
			parts = append(parts, strings.Repeat(" ", 2+ansi.StringWidth(n)))
			continue
		}
		parts = append(parts, ink(l, l.theme.Origins[i]).Render(l.s.Glyphs.Swatch)+" "+l.s.Base.Render(sentence(n)))
	}
	return strings.Join(parts, "   ")
}

func ink(l *look, c string) lipgloss.Style {
	if l.s.NoColor {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(c))
}

// origin is the colour of a source, or of the tools.
func origin(l *look, i int) string {
	if i >= 0 && i < len(l.theme.Origins) {
		return l.theme.Origins[i]
	}
	return l.s.Tokens.BorderStrong
}

// downloads is how much comes from each source: a bar in their colours, and what each is. L draws on a panel.
func downloads(l *look, b [5]int64, w int) []string {
	var total int64
	for _, n := range b {
		total += n
	}
	if total == 0 || w < 10 {
		return nil
	}
	var bar strings.Builder
	var legend [][]string
	used, g := 0, l.s.Glyphs
	for i, n := range b {
		if n == 0 {
			continue
		}
		cells := min(max(1, int(float64(n)/float64(total)*float64(w)+0.5)), w-used)
		if i == lastOf(b) {
			cells = w - used
		}
		full := g.Fill
		if l.s.NoColor { // the letters of the legend, so that the parts can be told apart
			full = engine.OriginNames[i][:1]
		}
		bar.WriteString(ink(l, origin(l, i)).Render(strings.Repeat(full, cells)))
		used += cells
		legend = append(legend, []string{ink(l, origin(l, i)).Render(g.Swatch), sentence(engine.OriginNames[i]), engine.HumanSize(n)})
	}
	out := []string{bar.String(), bar.String(), ""}
	return append(out, style.Grid(legend, 26, lipgloss.NewStyle().Width(2), l.s.Base.Width(14), l.s.Muted.Align(lipgloss.Right))...)
}

func lastOf(b [5]int64) (last int) {
	for i, n := range b {
		if n > 0 {
			last = i
		}
	}
	return last
}
