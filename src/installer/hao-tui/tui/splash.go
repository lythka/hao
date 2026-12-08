package tui

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/harmonica"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// wordmark is "hao" in half blocks. It carries the app's only gradient text.
var wordmark = []string{
	"██                          ",
	"██▀▀▀▀▄▄  ▀▀▀▀▀▀▄▄  ▄▄▀▀▀▀▄▄",
	"██    ██  ▄▄▀▀▀▀██  ██    ██",
	"▀▀    ▀▀  ▀▀▀▀▀▀▀▀    ▀▀▀▀  ",
}

// splash is the one authored moment: the wordmark draws in on a spring, the four sources' strip arrives under it, one
// highlight passes over the letters, and the app opens. It takes 1.6 seconds, and any key skips it.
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
	words := ""
	if p.frame >= wordsFrom {
		words = l.s.Muted.Render(version)
	}
	rows = append(rows, rule(l, ww, p.under.pos, "▀"), "", words)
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

// band is the first view's top, the earlier Home's: the wordmark with the four sources' strip, beside it the sources by
// name and the main action, and four facts as tiles (this Mac, the release, the image, the time). It takes at most ROOM
// rows: the wordmark goes first, the tiles last, and nothing is drawn where even the tiles do not fit.
func (m *UI) band(room int) []string {
	s, w := m.look.s, m.lay.w
	tiles := tileRows(s, m.firstTiles(), w, 24)
	if len(tiles) == 0 || room < len(tiles)+1 {
		return nil
	}
	tiles = append(tiles, "")
	ww := ansi.StringWidth(wordmark[0])
	if room < len(wordmark)+2+len(tiles) || w < ww+4+48 {
		return tiles
	}
	var mark []string
	for _, r := range wordmark {
		mark = append(mark, glow(&m.look, r, ww, -10))
	}
	mark = append(mark, rule(&m.look, ww, 1, "▀"))
	action := s.Action.Render(" enter ") + s.Base.Render("  ") + s.Title.Render("Make the USB installer")
	if n := m.make.offer.Minutes; n > 0 { // the longest that fits whole on its row
		for _, t := range []string{"   about %d minutes after the downloads", "   about %d minutes"} {
			if long := action + s.Muted.Render(fmt.Sprintf(t, n)); ansi.StringWidth(long) <= w-ww-4 {
				action = long
				break
			}
		}
	}
	right := []string{"", legend(&m.look, 1), "", action}
	return append(s.Columns(4, []int{ww, w - ww - 4}, mark, right), append([]string{""}, tiles...)...)
}

// firstTiles are the first view's four facts.
func (m *UI) firstTiles() []tile {
	on, f := surface(&m.look).s, &m.make
	var out []tile
	if t := m.o.This; t.MacOS != "" {
		chip := "Apple silicon"
		if t.Intel {
			chip = "Intel"
		}
		room := tile{"This Mac", "macOS " + t.MacOS + " · " + chip, engine.HumanSize(t.FreeBytes) + " free", on.Mark(engine.OK)}
		if need := f.offer.Need; need > 0 {
			room.line = "needs " + amount(need, t.FreeBytes) + " free"
			if t.FreeBytes < need {
				room.mark = on.Mark(engine.Fail)
			}
		}
		out = append(out, room)
	}
	release := tile{"Release", m.o.Version, "not signed", on.Mark(engine.Warn)}
	if m.o.Tools.Signed() {
		release.line, release.mark = "signed", on.Mark(engine.OK)
	}
	out = append(out, release)
	if len(f.macs) > 0 {
		c := f.macs[f.mac]
		image := tile{"Image", c.Model + " · " + macNote(c), "", ""}
		if c.Kind == "other" {
			image.value = "another Mac · " + macNote(c)
		}
		if parts := m.o.Installer.Drivers(c.Model); len(parts) > 0 {
			_, stops := problems(parts)
			image.line, image.mark = driverWords(parts), on.Mark(engine.OK)
			if stops {
				image.mark = on.Mark(engine.Warn)
			}
		}
		out = append(out, image)
	}
	var get int64
	for _, n := range f.offer.Sources {
		get += n
	}
	if n := f.offer.Minutes; n > 0 {
		out = append(out, tile{"Time", fmt.Sprintf("about %d min", n), "after " + engine.HumanSize(get) + " of downloads", ""})
	}
	return out
}
