package theme

import (
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Kind says where a theme comes from.
type Kind string

const (
	Brand     Kind = "brand"     // hao's own palette: the default
	Original  Kind = "original"  // made for hao
	Community Kind = "community" // a well-known open palette, credited
)

// Seed is a theme as it is written: the colours a designer chooses. Optional fields are derived when empty.
type Seed struct {
	ID, Name, Blurb string
	Kind            Kind
	Credit          string // community palettes: the palette and its licence

	BG, Text, Accent                string
	Success, Warning, Error, Info   string
	Origins                         [4]string // Golden Gate, Tahoe, OCLP, hao
	Glow                            []string  // the wordmark gradient, two or three stops
	Surface, Overlay, Muted, Border string    // optional: a palette's own values, kept when they pass
	Secondary                       string    // optional: a second accent for links and series
}

// Theme is a seed with every role filled in and checked.
type Theme struct {
	Seed
	Tokens style.Tokens
	// Track is the empty part of a progress bar; Tint is the accent at low strength, for a selected row's rail.
	Track, Tint string
}

// Derive fills every role from the seed. Body text meets 10:1 and secondary text 6.5:1 on canvas, surface and
// overlay (the owner asked for more contrast than WCAG's floor); status colours meet 4.5:1; marks, focus borders and
// origins meet 3:1 on the canvas.
func Derive(s Seed) Theme {
	bg := s.BG
	surface := pick(s.Surface, shift(bg, 0.03, 1.0))
	overlay := pick(s.Overlay, shift(bg, 0.055, 1.0))
	grounds := []string{bg, surface, overlay}
	text := ensure(s.Text, 10, grounds...)
	muted := ensure(pick(s.Muted, mix(text, bg, 0.30)), 6.5, grounds...)
	border := pick(s.Border, shift(bg, 0.12, 0.8))
	borderStrong := ensure(shift(bg, 0.30, 0.6), 3, bg, surface)
	disabledBG := shift(bg, 0.05, 0.8)
	disabled := ensure(mix(text, bg, 0.55), 3, disabledBG, bg)
	accent := ensure(s.Accent, 4.5, grounds...)
	secondary := ensure(pick(s.Secondary, mix(text, s.Info, 0.45)), 4.5, grounds...)
	emphasis := ensure(shift(text, 0.08, 0.5), 9, grounds...)
	// The cursor and the chosen row are the bright text and a neutral fill, not the accent: the accent is the one key of
	// the step's main action, and nothing else may look like it.
	selection := mix(bg, text, 0.16)
	onSelection := ensure(shift(text, 0.04, 0.6), 7, selection)
	t := style.Tokens{
		BG: bg, Surface: surface, Overlay: overlay,
		Text: text, Muted: muted, Emphasis: emphasis,
		Primary: accent, Secondary: secondary,
		Accent: accent, OnAccent: onFill(accent),
		Selection: selection, OnSelection: onSelection,
		Focus: emphasis, BorderFocused: emphasis,
		Border: border, BorderStrong: borderStrong,
		Disabled: disabled, DisabledBG: disabledBG,
		Success: ensure(s.Success, 4.5, grounds...), Warning: ensure(s.Warning, 4.5, grounds...),
		Error: ensure(s.Error, 4.5, grounds...), Info: ensure(s.Info, 4.5, grounds...),
	}
	t.OverlayMuted, t.OverlaySuccess, t.OverlayWarning, t.OverlayError, t.OverlayInfo = t.Muted, t.Success, t.Warning, t.Error, t.Info
	out := Theme{Seed: s, Tokens: t, Track: shift(bg, 0.09, 0.8), Tint: mix(bg, accent, 0.12)}
	for i, o := range s.Origins {
		out.Origins[i] = ensure(o, 3, bg, surface)
	}
	out.Glow = make([]string, len(s.Glow))
	for i, g := range s.Glow {
		out.Glow[i] = ensure(g, 3, bg)
	}
	return out
}

func pick(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

var (
	all  []Theme
	byID = map[string]int{}
)

func init() {
	for _, s := range seeds {
		th := Derive(s)
		byID[s.ID] = len(all)
		all = append(all, th)
	}
}

// All is every theme, brand first, then hao's originals, then community palettes.
func All() []Theme { return all }

// Default is the brand theme.
func Default() Theme { return all[0] }

// Get finds a theme by id, case and spaces ignored; ok is false for an unknown id.
func Get(id string) (Theme, bool) {
	i, ok := byID[strings.ReplaceAll(strings.ToLower(strings.TrimSpace(id)), " ", "-")]
	if !ok {
		return Default(), false
	}
	return all[i], true
}

// Index is a theme's position in All, or 0.
func Index(id string) int { return byID[id] }

// Brick is a layer of the stack in a source's colour: FILL is what is there, REST what is not there yet, each with its
// readable text. SHADE sets a brick apart from the one below it when both have the same source.
func (t Theme) Brick(source int, shade bool) (fill, onFill, rest, onRest string) {
	fill = t.Tokens.BorderStrong // the drive and the tools are no source
	if source >= 0 && source < len(t.Origins) {
		fill = t.Origins[source]
	}
	if shade {
		fill = mix(fill, t.BG, 0.18)
	}
	fill = ensure(fill, 4.7, "#101010") // the name on it is near black
	rest = mix(t.BG, fill, 0.2)
	return fill, OnFill(fill), rest, ensure(mix(t.Tokens.Text, rest, 0.12), 6.5, rest)
}

// Grounds are the three surfaces text is drawn on: the canvas, a panel and a dialog. Every role meets its floor on each.
func (t Theme) Grounds() []string { return []string{t.Tokens.BG, t.Tokens.Surface, t.Tokens.Overlay} }

// Source is the colour of source I (Golden Gate, Tahoe, OCLP, hao), or of the drive and tools that are no source.
func (t Theme) Source(i int) string {
	if i >= 0 && i < len(t.Origins) {
		return t.Origins[i]
	}
	return t.Tokens.BorderStrong
}
