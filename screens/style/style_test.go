package style

import (
	"image/color"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

func matchesColor(c color.Color, hex string) bool {
	if c == nil {
		return false
	}
	r, g, b, a := c.RGBA()
	x, y, z, alpha := lipgloss.Color(hex).RGBA()
	return r == x && g == y && b == z && a == alpha
}

var demo = Tokens{BG: "#101010", Surface: "#181818", Text: "#f0f0f0", Muted: "#b0b0b0", Primary: "#ff60ff", Secondary: "#68ffd6",
	Accent: "#6b50ff", OnAccent: "#fffaf1", Selection: "#6b50ff", OnSelection: "#fffaf1", Border: "#858392", Success: "#00ffb2", Warning: "#f5ef34", Error: "#ff577d"}

func TestGlyphTiersShareWidths(t *testing.T) {
	base := GlyphsFor(TierASCII)
	for _, tier := range []Tier{TierBox, TierUnicode, TierNerd} {
		g := GlyphsFor(tier)
		pairs := [][2]string{{base.Focus, g.Focus}, {base.Check, g.Check}, {base.Cross, g.Cross}, {base.Warn, g.Warn}, {base.Pending, g.Pending},
			{base.Bullet, g.Bullet}, {base.Expand, g.Expand}, {base.Collapse, g.Collapse}, {base.Ellipsis, g.Ellipsis}, {base.Separator, g.Separator},
			{base.Rule, g.Rule}, {base.FieldRule, g.FieldRule}, {base.VRule, g.VRule}, {base.Fill, g.Fill}, {base.Empty, g.Empty}}
		for _, p := range pairs {
			if ansi.StringWidth(p[0]) != ansi.StringWidth(p[1]) {
				t.Fatalf("tier %d glyph %q width %d differs from ASCII %q", tier, p[1], ansi.StringWidth(p[1]), p[0])
			}
		}
		if len(g.Ramp) != len(base.Ramp) {
			t.Fatalf("tier %d ramp has %d steps", tier, len(g.Ramp))
		}
		for _, r := range g.Ramp {
			if ansi.StringWidth(r) != 1 {
				t.Fatalf("ramp step %q is not one cell", r)
			}
		}
	}
	if GlyphsFor(TierASCII).Ellipsis != "~" || GlyphsFor(TierUnicode).Ellipsis != "…" {
		t.Fatal("ellipsis markers changed")
	}
}

func TestTruncateUsesTierMarker(t *testing.T) {
	g := GlyphsFor(TierUnicode)
	if got := g.Truncate("2026-09-14 deploy", 10); got != "2026-09-1…" {
		t.Fatalf("got %q", got)
	}
	if got := GlyphsFor(TierASCII).Truncate("hello world", 5); got != "hell~" {
		t.Fatalf("got %q", got)
	}
	if g.Truncate("short", 10) != "short" || g.Truncate("x", 0) != "" {
		t.Fatal("no-op cases changed")
	}
}

func TestNoColorStylesCarryNoColor(t *testing.T) {
	s := New(demo, WithoutColor())
	for name, st := range map[string]string{"selected": s.Selected.Render("x"), "action": s.Action.Render("x"), "title": s.Title.Render("x")} {
		if strings.Contains(st, "38;") || strings.Contains(st, "48;") {
			t.Fatalf("%s carries color: %q", name, st)
		}
	}
	colored := New(demo)
	if !strings.Contains(colored.Selected.Render("x"), "48;") {
		t.Fatal("colored selection lost its fill")
	}
	if colored.Frame(true).GetBorderStyle() != FamilyNormal.Border() {
		t.Fatal("default family is not normal")
	}
	if New(demo, WithFamily(FamilyRounded)).Frame(false).GetBorderStyle() != FamilyRounded.Border() {
		t.Fatal("family option ignored")
	}
}

func TestDisabledRendersExactPairWithoutExtraDimming(t *testing.T) {
	tokens := demo
	tokens.Disabled, tokens.DisabledBG = "#767A7A", "#E5E7E7"
	for _, test := range []struct {
		name       string
		tokens     Tokens
		background string
	}{
		{"explicit fill", tokens, tokens.DisabledBG},
		{"legacy canvas fallback", demo, demo.BG},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := New(test.tokens)
			content := s.Disabled.Render("disabled")
			screen := uv.NewScreenBuffer(8, 1)
			uv.NewStyledString(content).Draw(screen, screen.Bounds())
			for x := 0; x < 8; x++ {
				cell := screen.CellAt(x, 0)
				if !matchesColor(cell.Style.Fg, s.Tokens.Disabled) || !matchesColor(cell.Style.Bg, test.background) {
					t.Fatalf("disabled cell %d lost its foreground/fill pair: %+v", x, cell.Style)
				}
				if cell.Style.Attrs&uv.AttrFaint != 0 {
					t.Fatalf("disabled cell %d adds SGR 2 to the solved pair", x)
				}
			}
		})
	}
	plain := New(tokens, WithoutColor()).Disabled.Render("disabled")
	if ansi.Strip(plain) != "disabled" || strings.Contains(plain, "38;") || strings.Contains(plain, "48;") {
		t.Fatalf("no-color disabled output changed: %q", plain)
	}
}
