package style

import "github.com/charmbracelet/x/ansi"

// Tier is the glyph vocabulary a terminal can be trusted to show. Every tier
// renders each Glyphs field at the same cell width, so switching tiers never
// moves a column. Choose ASCII when TERM is dumb or LANG has no UTF-8, Nerd
// only when the user opted in; there is no reliable font probe.
type Tier int

const (
	TierASCII   Tier = iota // 7-bit only
	TierBox                 // ASCII markers, box-drawing borders
	TierUnicode             // common symbols: ✓ ✗ • ▌ …
	TierNerd                // Nerd Font private-use icons (opt in)
)

// Glyphs are the markers a screen draws beside text. Each field is one cell
// wide in every tier except the explicitly multi-cell Separator (three) and
// the progress ramps (one cell per step).
type Glyphs struct {
	Tier Tier

	Focus     string // marks the focused pane, field, or row
	Run       string // something that runs and is counted
	Pause     string // something a person holds
	Swatch    string // a colour in a legend
	Check     string
	Cross     string
	Warn      string
	Pending   string
	Bullet    string
	Expand    string   // collapsed node
	Collapse  string   // expanded node
	Ellipsis  string   // deliberate truncation marker
	Separator string   // between hints: " • " or " | "
	Rule      string   // horizontal rule cell
	FieldRule string   // short rule under a field value or link (brand rule lines)
	VRule     string   // vertical rule cell
	Fill      string   // progress filled cell
	Empty     string   // progress empty cell
	Ramp      []string // block ramp from empty to full, for sparklines
}

// GlyphsFor returns the glyph set of a tier.
func GlyphsFor(t Tier) Glyphs {
	switch t {
	case TierUnicode:
		return Glyphs{Tier: t, Focus: "▌", Run: "▸", Pause: "‖", Swatch: "■", Check: "✓", Cross: "✗", Warn: "!", Pending: "○", Bullet: "•",
			Expand: "▸", Collapse: "▾", Ellipsis: "…", Separator: " • ", Rule: "─", FieldRule: "▔", VRule: "│",
			Fill: "█", Empty: "░", Ramp: []string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"}}
	case TierNerd:
		return Glyphs{Tier: t, Focus: "▌", Run: "▸", Pause: "‖", Swatch: "■", Check: "", Cross: "", Warn: "", Pending: "", Bullet: "",
			Expand: "", Collapse: "", Ellipsis: "…", Separator: " • ", Rule: "─", FieldRule: "▔", VRule: "│",
			Fill: "█", Empty: "░", Ramp: []string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"}}
	case TierBox:
		return Glyphs{Tier: t, Focus: ">", Run: ">", Pause: "=", Swatch: "#", Check: "+", Cross: "x", Warn: "!", Pending: "o", Bullet: "*",
			Expand: "+", Collapse: "-", Ellipsis: "~", Separator: " | ", Rule: "─", FieldRule: "─", VRule: "│",
			Fill: "#", Empty: "-", Ramp: []string{" ", ".", ":", "-", "=", "+", "*", "#", "#"}}
	default:
		return Glyphs{Tier: t, Focus: ">", Run: ">", Pause: "=", Swatch: "#", Check: "+", Cross: "x", Warn: "!", Pending: "o", Bullet: "*",
			Expand: "+", Collapse: "-", Ellipsis: "~", Separator: " | ", Rule: "-", FieldRule: "-", VRule: "|",
			Fill: "#", Empty: "-", Ramp: []string{" ", ".", ":", "-", "=", "+", "*", "#", "#"}}
	}
}

// Truncate shortens s to width cells using the tier's ellipsis. It is the
// only sanctioned way to cut text: a bare clip leaves a partial date or
// number that reads as a different value.
func (g Glyphs) Truncate(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, g.Ellipsis)
}
