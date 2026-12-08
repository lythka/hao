package style_test

import (
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// Every theme's four sources give three tones that read and that are told apart: text on each 4.5:1, solid from pale,
// pale from ghost, and ghost from the canvas.
func TestTonesOfEverySource(t *testing.T) {
	for _, th := range theme.All() {
		s := style.New(th.Tokens)
		for i, colour := range th.Origins {
			x := s.Tones(colour)
			for _, c := range []struct {
				what     string
				a, b     string
				at_least float64
			}{{"text on solid", x.OnSolid, x.Solid, 4.5}, {"text on pale", x.OnPale, x.Pale, 4.5}, {"text on ghost", x.OnGhost, x.Ghost, 4.5},
				{"solid and pale", x.Solid, x.Pale, 2}, {"pale and ghost", x.Pale, x.Ghost, 1.4}, {"ghost and canvas", x.Ghost, th.Tokens.BG, 1.15}} {
				if got := style.Contrast(c.a, c.b); got < c.at_least {
					t.Errorf("%s, source %d: %s %.2f:1, wants %.1f", th.ID, i, c.what, got, c.at_least)
				}
			}
		}
	}
	if (style.New(theme.Default().Tokens, style.WithoutColor()).Tones("#4CCFD6") != style.Tones{}) {
		t.Error("tones without colour")
	}
}
