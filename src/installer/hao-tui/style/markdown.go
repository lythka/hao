package style

import (
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
)

// Markdown is TEXT as Glamour sets it W cells wide, in these styles' roles. A fault in it shows the source.
func (s Styles) Markdown(text string, w int) []string {
	// truecolor: the formatter's 256-colour default would move a token's colour off the one that was measured
	r, err := glamour.NewTermRenderer(glamour.WithStyles(s.MarkdownStyle()), glamour.WithWordWrap(w), glamour.WithChromaFormatter("terminal16m"))
	if err == nil {
		var out string
		if out, err = r.Render(text); err == nil {
			return strings.Split(strings.Trim(out, "\n"), "\n")
		}
	}
	return s.wrapLines(text, w, s.Base)
}

// MarkdownStyle is Glamour's configuration in these styles' roles: every colour of every element and of every code token
// is a role of the theme, so each meets its floor on the ground the text is drawn on (Tokens.BG of these styles: the
// canvas, a panel or a dialog). No stock Glamour or Chroma colour is left. Nothing has a fill: a code block is set off by
// its margin, and its ground is the ground of what is around it. The accent is not used: it is the main action's.
func (s Styles) MarkdownStyle() ansi.StyleConfig {
	if s.NoColor {
		st := styles.NoTTYStyleConfig
		var none uint
		st.Document.Margin = &none
		return st
	}
	k := s.Tokens
	text, muted, bright, second, rule := &k.Text, &k.Muted, &k.Emphasis, &k.Secondary, &k.Border
	yes, no := true, false
	var none uint
	two := uint(2)
	p := func(c *string) ansi.StylePrimitive { return ansi.StylePrimitive{Color: c} }
	bold := func(c *string) ansi.StylePrimitive { return ansi.StylePrimitive{Color: c, Bold: &yes} }
	head := func(prefix string) ansi.StyleBlock {
		return ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: prefix, Color: bright, Bold: &yes}}
	}
	return ansi.StyleConfig{
		Document:   ansi.StyleBlock{StylePrimitive: p(text), Margin: &none},
		BlockQuote: ansi.StyleBlock{StylePrimitive: p(muted), Indent: new(uint(1)), IndentToken: new("│ ")},
		Paragraph:  ansi.StyleBlock{StylePrimitive: p(text)},
		List:       ansi.StyleList{StyleBlock: ansi.StyleBlock{StylePrimitive: p(text)}, LevelIndent: 2},
		Heading:    ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{BlockSuffix: "\n", Color: bright, Bold: &yes}},
		H1:         head(""), H2: head(""), H3: head(""), H4: head(""), H5: head(""),
		H6:            ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Color: muted, Bold: &no}},
		Text:          p(text),
		Strikethrough: ansi.StylePrimitive{CrossedOut: &yes},
		Emph:          ansi.StylePrimitive{Italic: &yes},
		Strong:        bold(bright),
		// a rule is structure, not meaning: the border role, which has no contrast floor
		HorizontalRule:        ansi.StylePrimitive{Color: rule, Format: "\n────────\n"},
		Item:                  ansi.StylePrimitive{BlockPrefix: "• "},
		Enumeration:           ansi.StylePrimitive{BlockPrefix: ". "},
		Task:                  ansi.StyleTask{Ticked: "[✓] ", Unticked: "[ ] "},
		Link:                  ansi.StylePrimitive{Color: bright, Underline: &yes},
		LinkText:              bold(bright),
		Image:                 ansi.StylePrimitive{Color: bright, Underline: &yes},
		ImageText:             ansi.StylePrimitive{Color: muted, Format: "Image: {{.text}} →"},
		Code:                  ansi.StyleBlock{StylePrimitive: ansi.StylePrimitive{Prefix: " ", Suffix: " ", Color: second}},
		DefinitionDescription: ansi.StylePrimitive{BlockPrefix: "\n→ "},
		Table:                 ansi.StyleTable{StyleBlock: ansi.StyleBlock{StylePrimitive: p(text)}},
		CodeBlock: ansi.StyleCodeBlock{StyleBlock: ansi.StyleBlock{StylePrimitive: p(text), Margin: &two}, Chroma: &ansi.Chroma{
			Text: p(text), Name: p(text), NameOther: p(text), Operator: p(text), Punctuation: p(text),
			Error:   p(&k.Error),
			Comment: ansi.StylePrimitive{Color: muted, Italic: &yes}, CommentPreproc: p(muted), GenericSubheading: p(muted),
			Keyword: bold(bright), KeywordReserved: bold(bright), KeywordNamespace: bold(bright), KeywordType: p(bright),
			NameBuiltin: p(bright), NameTag: p(bright), NameAttribute: p(bright), NameClass: bold(bright), NameConstant: p(bright),
			NameDecorator: p(bright), NameException: p(bright), NameFunction: p(bright),
			Literal: p(second), LiteralNumber: p(second), LiteralDate: p(second), LiteralString: p(second), LiteralStringEscape: bold(second),
			GenericDeleted: p(&k.Error), GenericInserted: p(&k.Success), GenericEmph: ansi.StylePrimitive{Italic: &yes},
			GenericStrong: ansi.StylePrimitive{Bold: &yes},
		}},
	}
}
