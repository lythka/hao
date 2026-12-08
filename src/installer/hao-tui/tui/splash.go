package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/harmonica"
	"github.com/charmbracelet/x/ansi"
)

// wordmark is "hao" in half blocks. It carries the app's only gradient.
var wordmark = []string{
	"██                          ",
	"██▀▀▀▀▄▄  ▀▀▀▀▀▀▄▄  ▄▄▀▀▀▀▄▄",
	"██    ██  ▄▄▀▀▀▀██  ██    ██",
	"▀▀    ▀▀  ▀▀▀▀▀▀▀▀    ▀▀▀▀  ",
}

// splash draws the wordmark in, once, in well under a second.
type splash struct {
	frame int
	drawn *spring
}

const splashFrames = 24

func newSplash() *splash {
	p := newSpring(0)
	p.s = harmonica.NewSpring(harmonica.FPS(fps), 9, 1)
	p.aim(float64(ansi.StringWidth(wordmark[0])), true)
	return &splash{drawn: p}
}

// step advances one frame and reports the end.
func (p *splash) step() bool {
	p.frame++
	p.drawn.step()
	return p.frame >= splashFrames
}

func (p *splash) view(l *look, w, h int, version string) []string {
	rows := make([]string, 0, len(wordmark)+2)
	for _, r := range wordmark {
		rows = append(rows, glow(l, r, int(p.drawn.pos+0.5)))
	}
	rows = append(rows, "", l.s.Muted.Render(strings.TrimSpace("macOS 27 for Intel Macs  "+version)))
	return strings.Split(lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, strings.Join(rows, "\n")), "\n")
}

// glow is ROW in the theme's gradient; the cells from DRAWN on are blank.
func glow(l *look, row string, drawn int) string {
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
		b.WriteString(l.s.Base.Foreground(c).Bold(true).Render(string(cells[i])))
	}
	return b.String()
}

func smallName(l *look) string {
	if l.s.NoColor {
		return l.s.Title.Render("hao")
	}
	return glow(l, "hao", 3)
}
