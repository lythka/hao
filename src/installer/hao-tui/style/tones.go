package style

import (
	"math"

	colorful "github.com/lucasb-eyer/go-colorful"
)

// Tones are the three tones of one source's colour on the canvas, each with its own readable text. They say how far a
// layer of the image is: Solid is made, Pale is its files are here (or arriving), Ghost is waiting. A theme gives the
// source's one colour; the tones are computed from it, never picked.
type Tones struct {
	Solid, OnSolid string
	Pale, OnPale   string
	Ghost, OnGhost string
}

// The mixes of the source's colour into the canvas, in OKLab, and the contrast every text keeps on its tone.
const (
	paleMix   = 0.40
	ghostMix  = 0.14
	toneText  = 4.5
	ghostEdge = 1.15 // a waiting brick against the canvas
	paleEdge  = 1.45 // what is here against what waits
)

// Tones are COLOUR's three tones on the canvas of S. Without colour there are none: the stack draws glyphs instead.
func (s Styles) Tones(colour string) Tones {
	if s.NoColor || colour == "" {
		return Tones{}
	}
	bg, text, muted := hexColour(s.Tokens.BG), hexColour(s.Tokens.Text), hexColour(s.Tokens.Muted)
	// Solid: the source's colour, lightened until dark text of its own hue reads on it.
	solid := hexColour(colour)
	dark := func(c colorful.Color) colorful.Color {
		_, ch, h := c.OkLch()
		return colorful.OkLch(0.17, math.Min(ch, 0.04), h).Clamped()
	}
	for i := 0; i < 100 && contrast(dark(solid), solid) < toneText; i++ {
		solid = lighten(solid, 0.01)
	}
	// Pale: less of the colour while the theme's text does not read on it; the text is raised when that is not enough.
	mix := paleMix
	pale := bg.BlendOkLab(solid, mix).Clamped()
	for mix > 0.25 && contrast(text, pale) < toneText {
		mix -= 0.01
		pale = bg.BlendOkLab(solid, mix).Clamped()
	}
	// Ghost: enough of the colour that the brick's shape is there on the darkest canvas.
	gmix := ghostMix
	ghost := bg.BlendOkLab(solid, gmix).Clamped()
	for gmix < 0.3 && contrast(ghost, bg) < ghostEdge {
		gmix += 0.01
		ghost = bg.BlendOkLab(solid, gmix).Clamped()
	}
	// Pale stays apart from ghost, as far as its text allows.
	for mix < 0.6 && contrast(pale, ghost) < paleEdge {
		next := bg.BlendOkLab(solid, mix+0.01).Clamped()
		if contrast(text, next) < toneText {
			break
		}
		mix, pale = mix+0.01, next
	}
	return Tones{
		Solid: solid.Hex(), OnSolid: dark(solid).Hex(),
		Pale: pale.Hex(), OnPale: raise(text, pale).Hex(),
		Ghost: ghost.Hex(), OnGhost: raise(muted, ghost).Hex(),
	}
}

func hexColour(s string) colorful.Color {
	c, err := colorful.Hex(s)
	if err != nil {
		return colorful.Color{}
	}
	return c
}

// lighten raises C's OKLCH lightness by DL, hue kept, chroma eased near white so it stays in gamut.
func lighten(c colorful.Color, dl float64) colorful.Color {
	l, ch, h := c.OkLch()
	l = math.Min(1, l+dl)
	if l > 0.85 {
		ch *= 0.97
	}
	return colorful.OkLch(l, ch, h).Clamped()
}

// raise lightens the text FG until it reads on GROUND.
func raise(fg, ground colorful.Color) colorful.Color {
	for i := 0; i < 200 && contrast(fg, ground) < toneText; i++ {
		fg = lighten(fg, 0.005)
	}
	return fg
}

// Contrast is the WCAG 2 contrast ratio of two "#RRGGBB" colours.
func Contrast(a, b string) float64 { return contrast(hexColour(a), hexColour(b)) }

func contrast(a, b colorful.Color) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func luminance(c colorful.Color) float64 {
	lin := func(v float64) float64 {
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}
