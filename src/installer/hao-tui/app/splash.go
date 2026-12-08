package app

import (
	"strings"

	"github.com/charmbracelet/harmonica"
)

// splash is the one authored moment (DESIGN.md): the wordmark draws in left to right on a spring, the provenance
// strip fills under it as the four sources arrive, one highlight passes, and it settles into the app in about
// 1.6 s. Any key skips it; with motion off it never plays.
type splash struct {
	frame  int
	reveal Spring
	strip  Spring
}

func newSplash() *splash {
	sp := &splash{reveal: NewSpring(0), strip: NewSpring(0)}
	sp.reveal.s = harmonica.NewSpring(harmonica.FPS(fps), 5.0, 1.0) // slower than the app's springs: it is the one moment
	sp.strip.s = harmonica.NewSpring(harmonica.FPS(fps), 5.5, 1.0)
	sp.reveal.To = float64(WordmarkWidth(true))
	return sp
}

const splashFrames = 48

// step advances one frame and reports whether the splash is over.
func (sp *splash) step(c *Ctx) bool {
	sp.frame++
	sp.reveal.Step(c.Motion)
	if sp.frame >= 11 {
		sp.strip.To = 1
	}
	sp.strip.Step(c.Motion)
	return sp.frame >= splashFrames || !c.Motion
}

func (sp *splash) view(c *Ctx, w, h int) string {
	s := c.S
	big := w >= 40
	ww := WordmarkWidth(big)
	shine := -1.0
	if sp.frame >= 20 && sp.frame < 40 {
		shine = float64(sp.frame-20) / 20 * float64(ww+8)
	}
	mark := Wordmark(c, big, int(sp.reveal.Pos+0.5), shine)
	lines := append([]string{}, mark...)
	lines = append(lines, Strip(c, ww, sp.strip.Pos, stripGlyph(s)), "")
	sub := "macOS 27 for Intel Macs"
	if c.Release != nil {
		sub += "  ·  " + c.Release.Version
	}
	if sp.frame >= 15 {
		lines = append(lines, s.Muted.Render(sub))
	} else {
		lines = append(lines, "")
	}
	out := make([]string, h)
	top := max(0, (h-len(lines))/2-1)
	for i := range out {
		line := ""
		if j := i - top; j >= 0 && j < len(lines) {
			line = lines[j]
		}
		out[i] = center(line, w, s.Base)
	}
	return strings.Join(out, "\n")
}
