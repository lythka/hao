package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/harmonica"
	"github.com/charmbracelet/x/ansi"
)

// wordmark is "hao" in half blocks. It carries the app's only gradient text.
var wordmark = []string{
	"██                          ",
	"██▀▀▀▀▄▄  ▀▀▀▀▀▀▄▄  ▄▄▀▀▀▀▄▄",
	"██    ██  ▄▄▀▀▀▀██  ██    ██",
	"▀▀    ▀▀  ▀▀▀▀▀▀▀▀    ▀▀▀▀  ",
}

// splash is the one authored moment: the wordmark draws in on a spring, the four sources arrive under it, one highlight
// passes over the letters, and the app opens. It takes 1.6 seconds, and any key skips it.
type splash struct {
	frame        int
	drawn, under *spring
}

const (
	splashFrames = 48
	lineFrom     = 11 // the frame the sources' line starts
	wordsFrom    = 15 // the line of words
	shineFrom    = 20 // the highlight, for as many frames
)

func newSplash() *splash {
	p := &splash{drawn: newSpring(0), under: newSpring(0)}
	p.drawn.s = harmonica.NewSpring(harmonica.FPS(fps), 5, 1) // slower than the app's own springs
	p.under.s = harmonica.NewSpring(harmonica.FPS(fps), 5.5, 1)
	p.drawn.aim(float64(ansi.StringWidth(wordmark[0])), true)
	return p
}

// step advances one frame and reports the end.
func (p *splash) step() bool {
	if p.frame++; p.frame >= lineFrom {
		p.under.aim(1, true)
	}
	p.drawn.step()
	p.under.step()
	return p.frame >= splashFrames
}

func (p *splash) view(l *look, w, h int, version string) []string {
	ww := ansi.StringWidth(wordmark[0])
	shine := -10.0
	if at := p.frame - shineFrom; at >= 0 && at < shineFrom {
		shine = float64(at) / shineFrom * float64(ww+8)
	}
	var rows []string
	for _, r := range wordmark {
		rows = append(rows, glow(l, r, int(p.drawn.pos+0.5), shine))
	}
	line := strings.Repeat(" ", ww)
	if n := int(p.under.pos*float64(ww) + 0.5); n > 0 {
		line = ansi.Truncate(sources(l, ww, 1), n, "") + strings.Repeat(" ", ww-n)
	}
	words := ""
	if p.frame >= wordsFrom {
		words = l.s.Muted.Render(strings.TrimSpace("macOS 27 for Intel Macs  " + version))
	}
	rows = append(rows, line, "", words)
	return strings.Split(lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, lipgloss.JoinVertical(lipgloss.Center, rows...)), "\n")
}

// glow is ROW in the theme's gradient. The cells from DRAWN on are blank, and those around SHINE are lifted towards white.
func glow(l *look, row string, drawn int, shine float64) string {
	cells := []rune(row)
	for i := drawn; i < len(cells); i++ {
		cells[i] = ' '
	}
	if l.s.NoColor {
		return string(cells)
	}
	var stops []color.Color
	for _, g := range l.theme.Glow {
		stops = append(stops, lipgloss.Color(g))
	}
	var b strings.Builder
	for i, c := range lipgloss.Blend1D(len(cells), stops...) {
		if d := max(float64(i)-shine, shine-float64(i)); d < 4 {
			c = lipgloss.Blend1D(21, c, lipgloss.Color(l.s.Tokens.Emphasis))[int(11*(1-d/4))]
		}
		b.WriteString(l.s.Base.Foreground(c).Bold(true).Render(string(cells[i])))
	}
	return b.String()
}

func smallName(l *look) string {
	if l.s.NoColor {
		return l.s.Title.Render("hao")
	}
	return glow(l, "hao", 3, -10)
}
