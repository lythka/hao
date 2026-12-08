package app

import (
	"strings"

	"charm.land/glamour/v2"
	gansi "charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
)

// glamour's documents use a style built from the active theme, so release notes and explanations read like the
// rest of the app in every theme. Rendering is cached by theme, width and text: it is not cheap.
type mdKey struct {
	theme string
	width int
	text  string
}

var mdCache = map[mdKey][]string{}

func sp(s string) *string { return &s }
func bp(b bool) *bool     { return &b }

func glamourStyle(c *Ctx) gansi.StyleConfig {
	st := styles.DarkStyleConfig
	if c.NoColor {
		return styles.NoTTYStyleConfig
	}
	k := c.Theme.Tokens
	zero := uint(0)
	st.Document.Margin = &zero
	st.Document.Color = sp(k.Text)
	st.Document.BackgroundColor = nil
	st.Heading.Color = sp(k.Emphasis)
	st.H1.Prefix, st.H1.Suffix = "", ""
	st.H1.Color, st.H1.BackgroundColor, st.H1.Bold = sp(k.Emphasis), nil, bp(true)
	st.H2.Prefix, st.H2.Color = "", sp(k.Emphasis)
	st.H3.Prefix, st.H3.Color = "", sp(k.Accent)
	st.H4.Prefix, st.H4.Color = "", sp(k.Muted)
	st.Link.Color, st.LinkText.Color = sp(k.Info), sp(k.Info)
	st.Strong.Color = sp(k.Emphasis)
	st.Emph.Color = sp(k.Text)
	st.Code.Color, st.Code.BackgroundColor = sp(k.Accent), sp(k.Surface)
	st.Code.Prefix, st.Code.Suffix = " ", " "
	st.CodeBlock.Color = sp(k.Text)
	st.CodeBlock.Margin = &zero
	st.BlockQuote.Color = sp(k.Muted)
	st.BlockQuote.Indent = func() *uint { u := uint(1); return &u }()
	st.BlockQuote.IndentToken = sp("│ ")
	st.Item.BlockPrefix = "• "
	st.Enumeration.Color = sp(k.Muted)
	st.HorizontalRule.Color = sp(k.Border)
	st.Table.Color = sp(k.Text)
	return st
}

// Markdown renders TEXT at width w in the theme. A rendering failure shows the source as plain lines.
func Markdown(c *Ctx, text string, w int) []string {
	key := mdKey{c.Theme.ID + boolKey(c.NoColor), w, text}
	if out, ok := mdCache[key]; ok {
		return out
	}
	r, err := glamour.NewTermRenderer(glamour.WithStyles(glamourStyle(c)), glamour.WithWordWrap(w))
	var out []string
	if err == nil {
		var s string
		if s, err = r.Render(text); err == nil {
			out = strings.Split(strings.Trim(s, "\n"), "\n")
		}
	}
	if err != nil {
		out = wrap(text, w, c.S.Base)
	}
	if len(mdCache) > 64 {
		mdCache = map[mdKey][]string{}
	}
	mdCache[key] = out
	return out
}

func boolKey(b bool) string {
	if b {
		return "/plain"
	}
	return ""
}
