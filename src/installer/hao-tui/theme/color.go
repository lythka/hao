// Package theme holds hao's dark themes. A theme is written as a few seed colours (canvas, text, accent, the four
// statuses, the four origins and the wordmark glow); every other role is derived in OKLCH and then pushed, along
// lightness only, until it meets its contrast floor. So a community palette keeps its hues and still reads: text
// 4.5:1 on every surface it sits on, marks and borders that carry meaning 3:1.
//
// hao is dark only. There is no light theme and no switching on the terminal's background.
package theme

import (
	"fmt"
	"math"

	colorful "github.com/lucasb-eyer/go-colorful"
)

// hex parses "#RRGGBB"; a bad seed is a programming error, caught by the tests over every theme.
func hex(s string) colorful.Color {
	c, err := colorful.Hex(s)
	if err != nil {
		panic(fmt.Sprintf("theme: bad colour %q", s))
	}
	return c
}

func toHex(c colorful.Color) string { return c.Clamped().Hex() }

// Luminance is WCAG 2 relative luminance.
func Luminance(s string) float64 {
	c := hex(s)
	lin := func(v float64) float64 {
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// Contrast is the WCAG 2 contrast ratio of two "#RRGGBB" colours.
func Contrast(a, b string) float64 {
	la, lb := Luminance(a), Luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// shift moves a colour's OKLCH lightness by dl and scales its chroma, keeping its hue.
func shift(s string, dl, chroma float64) string {
	l, c, h := hex(s).OkLch()
	return toHex(colorful.OkLch(clamp(l+dl, 0, 1), c*chroma, h))
}

// mix blends a toward b by t in OKLab.
func mix(a, b string, t float64) string { return toHex(hex(a).BlendOkLab(hex(b), t)) }

// Mix is mix for callers outside the package (gradients, tints).
func Mix(a, b string, t float64) string { return mix(a, b, t) }

// ensure raises (on a dark ground) the lightness of fg, hue kept, until it reaches min contrast on every ground. Chroma
// eases off near white so the colour stays in gamut instead of clipping to a different hue.
func ensure(fg string, min float64, grounds ...string) string {
	ok := func(c string) bool {
		for _, g := range grounds {
			if Contrast(c, g) < min {
				return false
			}
		}
		return true
	}
	if ok(fg) {
		return fg
	}
	l, c, h := hex(fg).OkLch()
	for i := 0; i < 200; i++ {
		l = math.Min(1, l+0.005)
		if l > 0.85 {
			c *= 0.97
		}
		out := toHex(colorful.OkLch(l, c, h))
		if ok(out) || l >= 1 {
			return out
		}
	}
	return "#FFFFFF"
}

// onFill is the readable text colour for a fill: a near-black of the fill's own hue, or a near-white when the fill
// is too dark for that; whichever reads better.
func onFill(fill string) string {
	_, c, h := hex(fill).OkLch()
	dark := toHex(colorful.OkLch(0.17, math.Min(c, 0.04), h))
	light := toHex(colorful.OkLch(0.98, math.Min(c, 0.02), h))
	if Contrast(dark, fill) >= Contrast(light, fill) {
		return dark
	}
	return light
}

// HueGap is the OKLCH hue distance of two colours in degrees, 0..180.
func HueGap(a, b string) float64 {
	_, _, ha := hex(a).OkLch()
	_, _, hb := hex(b).OkLch()
	d := math.Abs(ha - hb)
	if d > 180 {
		d = 360 - d
	}
	return d
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// OnFill is the readable text colour for any fill, as the derivation picks it for the accent.
func OnFill(fill string) string { return onFill(fill) }

// Ensure is ensure for callers outside the package: FG with its lightness raised, hue kept, until it reaches MIN contrast
// on every one of GROUNDS. The tones of a source (style/tones.go) are solved with it.
func Ensure(fg string, min float64, grounds ...string) string { return ensure(fg, min, grounds...) }

// OkLab is a colour's OKLab coordinates.
func OkLab(s string) (l, a, b float64) { return hex(s).OkLab() }

// Distance is how far apart two colours are in OKLab: about 0.02 is the smallest difference people see side by side.
func Distance(x, y string) float64 {
	l1, a1, b1 := OkLab(x)
	l2, a2, b2 := OkLab(y)
	return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2))
}
