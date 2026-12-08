// Package style turns a semantic palette into the small set of Lip Gloss
// styles, glyphs, and border decisions that the rest of the skeleton shares.
//
// The package deliberately consumes an interface, Palette, so a host can wire
// its own theme module without importing anything from this collection.
package style

import (
	"image/color"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
)

// Tokens are the semantic colors a screen needs, as "#RRGGBB" strings. A
// field is named for its purpose, never for its hue. Fill roles (Accent,
// Selection) carry their own readable text roles (OnAccent, OnSelection).
type Tokens struct {
	BG, Surface                                                             string
	Text, Muted                                                             string
	Primary, Secondary                                                      string
	Accent, OnAccent                                                        string
	Selection, OnSelection                                                  string
	Border                                                                  string
	Success, Warning, Error                                                 string
	Emphasis, Focus, BorderFocused, BorderStrong                            string
	Overlay, Disabled, DisabledBG, Info                                     string
	OverlayMuted, OverlaySuccess, OverlayWarning, OverlayError, OverlayInfo string
}

// Palette is the only contract the skeleton has with a theme. Tokens itself
// satisfies it, so a host can pass a literal or adapt its own palette type.
type Palette interface {
	Tokens() Tokens
}

// Tokens implements Palette.
func (t Tokens) Tokens() Tokens { return t }

// Family is the border family locked for one screen. Mixing families on one
// screen is the most common templated-dashboard tell; choose once per app.
type Family int

const (
	FamilyNormal  Family = iota // ┌─┐ single lines
	FamilyRounded               // ╭─╮
	FamilyThick                 // ┏━┓
	FamilyDouble                // ╔═╗
	FamilyHidden                // spaces: reserves the cells without drawing
	FamilyASCII                 // +-+ for terminals without box drawing
)

// Border returns the Lip Gloss border for the family.
func (f Family) Border() lipgloss.Border {
	switch f {
	case FamilyRounded:
		return lipgloss.RoundedBorder()
	case FamilyThick:
		return lipgloss.ThickBorder()
	case FamilyDouble:
		return lipgloss.DoubleBorder()
	case FamilyHidden:
		return lipgloss.HiddenBorder()
	case FamilyASCII:
		return lipgloss.ASCIIBorder()
	default:
		return lipgloss.NormalBorder()
	}
}

// Styles is the complete style set a screen renders from. Every style is a
// text style: geometry (padding, borders, sizes) is applied by the caller so
// a style slot can never change a component's allocation.
type Styles struct {
	Tokens  Tokens
	Family  Family
	Glyphs  Glyphs
	NoColor bool

	Base      lipgloss.Style // body text on the canvas
	Surface   lipgloss.Style // body text on a component surface
	Overlay   lipgloss.Style // body text on a modal surface
	Title     lipgloss.Style // section and panel titles
	Muted     lipgloss.Style // captions, hints, secondary values
	Key       lipgloss.Style // key names in the footer key bar
	Hint      lipgloss.Style // hint action words
	Separator lipgloss.Style // hint separators, rules, dividers
	Selected  lipgloss.Style // matched fill and text for the selected row
	Action    lipgloss.Style // matched fill and text for the one primary action
	Focus     lipgloss.Style // focus marker beside the focused pane or field
	Success   lipgloss.Style
	Warning   lipgloss.Style
	Error     lipgloss.Style
	Info      lipgloss.Style
	Disabled  lipgloss.Style
	BorderFg  lipgloss.Style // unfocused frame color, as a foreground
	FocusedFg lipgloss.Style // focused frame color, as a foreground
}

// Option configures New.
type Option func(*Styles)

// WithFamily locks the border family for the screen.
func WithFamily(f Family) Option { return func(s *Styles) { s.Family = f } }

// WithGlyphs selects the glyph tier; see Tier.
func WithGlyphs(t Tier) Option { return func(s *Styles) { s.Glyphs = GlyphsFor(t) } }

// WithoutColor produces styles that carry no color at all, so markers and
// weight must do the work. Use it when NO_COLOR is set or the profile is
// Ascii; it is the reading every screen must survive.
func WithoutColor() Option { return func(s *Styles) { s.NoColor = true } }

// New builds every style from the palette. Glyphs default to the Unicode tier
// and the border family to FamilyNormal; both are per-screen decisions.
func New(p Palette, opts ...Option) Styles {
	t := p.Tokens()
	// Older host palettes retain their existing appearance until they provide
	// explicit semantic roles. Collection adapters populate every role.
	for _, pair := range []struct {
		dst      *string
		fallback string
	}{
		{&t.Emphasis, t.Primary}, {&t.Focus, t.Primary}, {&t.BorderFocused, t.Primary},
		{&t.BorderStrong, t.Border}, {&t.Overlay, t.Surface}, {&t.Disabled, t.Muted}, {&t.Info, t.Secondary},
		{&t.DisabledBG, t.BG},
		{&t.OverlayMuted, t.Muted}, {&t.OverlaySuccess, t.Success}, {&t.OverlayWarning, t.Warning},
		{&t.OverlayError, t.Error}, {&t.OverlayInfo, t.Info},
	} {
		if *pair.dst == "" {
			*pair.dst = pair.fallback
		}
	}
	s := Styles{Tokens: t, Family: FamilyNormal, Glyphs: GlyphsFor(TierUnicode)}
	for _, o := range opts {
		o(&s)
	}
	if s.NoColor {
		plain := lipgloss.NewStyle()
		s.Base, s.Surface, s.Overlay, s.Hint, s.Separator, s.Muted = plain, plain, plain, plain, plain, plain
		s.Title, s.Key, s.Focus, s.Selected, s.Action = plain.Bold(true), plain.Bold(true), plain.Bold(true), plain.Bold(true).Reverse(true), plain.Bold(true).Reverse(true)
		s.Success, s.Warning, s.Error = plain, plain, plain.Bold(true)
		s.Info, s.Disabled = plain, plain.Faint(true)
		s.BorderFg, s.FocusedFg = plain, plain.Bold(true)
		if s.Glyphs.Tier > TierASCII && s.Family != FamilyASCII {
			// Keep the chosen tier: NoColor is about color, not fonts.
			_ = s
		}
		return s
	}
	c := lipgloss.Color
	s.Base = lipgloss.NewStyle().Foreground(c(t.Text)).Background(c(t.BG))
	s.Surface = s.Base.Background(c(t.Surface))
	s.Overlay = s.Base.Background(c(t.Overlay))
	s.Title = s.Base.Foreground(c(t.Emphasis)).Bold(true)
	s.Muted = s.Base.Foreground(c(t.Muted))
	s.Key = s.Base.Foreground(c(t.Emphasis)).Bold(true)
	s.Hint = s.Base.Foreground(c(t.Muted))
	s.Separator = s.Base.Foreground(c(t.Border))
	s.Selected = lipgloss.NewStyle().Foreground(c(t.OnSelection)).Background(c(t.Selection)).Bold(true)
	s.Action = lipgloss.NewStyle().Foreground(c(t.OnAccent)).Background(c(t.Accent)).Bold(true)
	s.Focus = s.Base.Foreground(c(t.Focus)).Bold(true)
	s.Success = s.Base.Foreground(c(t.Success))
	s.Warning = s.Base.Foreground(c(t.Warning))
	s.Error = s.Base.Foreground(c(t.Error)).Bold(true)
	s.Info = s.Base.Foreground(c(t.Info))
	// The disabled foreground is solved against this fill. Extra dimming would
	// lower its contrast again, so the pair is rendered without SGR 2.
	s.Disabled = s.Base.Foreground(c(t.Disabled)).Background(c(t.DisabledBG))
	s.BorderFg = s.Base.Foreground(c(t.Border))
	s.FocusedFg = s.Base.Foreground(c(t.BorderFocused))
	return s
}

// OnOverlay rebuilds styles for modal content, including colors solved for
// that surface. Action and selection fills retain their own text pairing.
func (s Styles) OnOverlay() Styles {
	t := s.Tokens
	t.BG, t.Surface = t.Overlay, t.Overlay
	t.Border, t.BorderFocused = t.BorderStrong, t.BorderStrong
	t.Muted, t.Success, t.Warning, t.Error, t.Info = t.OverlayMuted, t.OverlaySuccess, t.OverlayWarning, t.OverlayError, t.OverlayInfo
	opts := []Option{WithFamily(s.Family), WithGlyphs(s.Glyphs.Tier)}
	if s.NoColor {
		opts = append(opts, WithoutColor())
	}
	return New(t, opts...)
}

// OnSurface rebuilds styles for content on a raised panel: the panel's fill is the ground of every role, so a
// row built from them never shows the canvas through a gap.
func (s Styles) OnSurface() Styles {
	t := s.Tokens
	t.BG = t.Surface
	opts := []Option{WithFamily(s.Family), WithGlyphs(s.Glyphs.Tier)}
	if s.NoColor {
		opts = append(opts, WithoutColor())
	}
	return New(t, opts...)
}

// Raised are the styles of a block on a panel, such as a tile in it: their ground is the panel's fill and their own fill
// the overlay's, one step lighter, as a panel is on the canvas. Every role was solved for the overlay too.
func (s Styles) Raised() Styles {
	t := s.Tokens
	t.BG, t.Surface = t.Surface, t.Overlay
	opts := []Option{WithFamily(s.Family), WithGlyphs(s.Glyphs.Tier)}
	if s.NoColor {
		opts = append(opts, WithoutColor())
	}
	return New(t, opts...)
}

// OverlayContent retargets cached ANSI from canvas roles to modal roles.
// Explicit action fills retain their own label contrast.
func (s Styles) OverlayContent(content string, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	o := s.OnOverlay()
	screen := uv.NewScreenBuffer(width, height)
	uv.NewStyledString(content).Draw(screen, screen.Bounds())
	if !s.NoColor {
		pairs := [][2]string{{s.Tokens.Muted, o.Tokens.Muted}, {s.Tokens.Success, o.Tokens.Success},
			{s.Tokens.Warning, o.Tokens.Warning}, {s.Tokens.Error, o.Tokens.Error}, {s.Tokens.Info, o.Tokens.Info}}
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				c := screen.CellAt(x, y)
				if c == nil || c.Width == 0 {
					continue
				}
				if c.Style.Bg != nil && !matchesColor(c.Style.Bg, s.Tokens.BG) && !matchesColor(c.Style.Bg, s.Tokens.Surface) {
					continue
				}
				c.Style.Bg = o.Base.GetBackground()
				if c.Style.Fg == nil {
					c.Style.Fg = o.Base.GetForeground()
				}
				for _, pair := range pairs {
					if matchesColor(c.Style.Fg, pair[0]) {
						c.Style.Fg = lipgloss.Color(pair[1])
						break
					}
				}
			}
		}
	}
	return screen.Render()
}

func matchesColor(c color.Color, hex string) bool {
	if c == nil {
		return false
	}
	r, g, b, a := c.RGBA()
	x, y, z, alpha := lipgloss.Color(hex).RGBA()
	return r == x && g == y && b == z && a == alpha
}

// Frame returns the frame style for a bordered region: the locked family,
// a focus-dependent border color, and no padding. Callers subtract
// GetHorizontalFrameSize/GetVerticalFrameSize before sizing the child.
func (s Styles) Frame(focused bool) lipgloss.Style {
	fg := s.BorderFg.GetForeground()
	if focused {
		fg = s.FocusedFg.GetForeground()
	}
	f := lipgloss.NewStyle().Border(s.Family.Border())
	if s.NoColor {
		return f
	}
	return f.BorderForeground(fg).BorderBackground(lipgloss.Color(s.Tokens.BG))
}
