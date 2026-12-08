package style

import (
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/styles"
)

// Markdown is TEXT as Glamour sets it W cells wide, in these styles' roles. A fault in it shows the source.
func (s Styles) Markdown(text string, w int) []string {
	st, k := styles.DarkStyleConfig, s.Tokens
	if s.NoColor {
		st = styles.NoTTYStyleConfig
	} else {
		st.Document.Color, st.Document.BackgroundColor = &k.Text, nil
		st.Heading.Color = &k.Emphasis
		st.H1.Prefix, st.H1.Suffix, st.H1.Color, st.H1.BackgroundColor = "", "", &k.Emphasis, nil
		st.H2.Prefix, st.H3.Prefix, st.H3.Color = "", "", &k.Accent
		st.Link.Color, st.LinkText.Color, st.Strong.Color = &k.Info, &k.Info, &k.Emphasis
		st.Code.Color, st.Code.BackgroundColor = &k.Accent, nil
		st.Code.Prefix, st.Code.Suffix = "", ""
		st.HorizontalRule.Color = &k.Border
	}
	var none uint
	st.Document.Margin = &none
	r, err := glamour.NewTermRenderer(glamour.WithStyles(st), glamour.WithWordWrap(w))
	if err == nil {
		var out string
		if out, err = r.Render(text); err == nil {
			return strings.Split(strings.Trim(out, "\n"), "\n")
		}
	}
	return s.wrapLines(text, w, s.Base)
}
