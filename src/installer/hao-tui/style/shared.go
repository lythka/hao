package style

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Mark is a state's one-cell mark, the same on every screen and readable without colour.
func (s Styles) Mark(st engine.State) string {
	g := s.Glyphs
	switch st {
	case engine.OK:
		return s.Success.Render(g.Check)
	case engine.Warn:
		return s.Warning.Render(g.Warn)
	case engine.Fail:
		return s.Error.Render(g.Cross)
	case engine.Info:
		return s.Info.Render("i")
	case engine.Active: // running, or the step that is open: the cursor's mark is for the chosen row alone
		return s.Focus.Render(g.Run)
	}
	return s.Muted.Render(g.Pending)
}

// Card is how a run ended, w cells wide: the mark and title; the facts as label and value rows (values wrap: "Next"
// is an instruction the user must read whole); why and cause; what was left as it was; then what the user can do.
// The installer's end, hao's run.end in Tools and the card printed after the app exits all draw it.
func (s Styles) Card(o engine.Outcome, w int) []string {
	mark := s.Mark(engine.Fail)
	if o.OK {
		mark = s.Mark(engine.OK)
	}
	out := []string{mark + s.Title.Render(" "+o.Title)}
	facts := append([]engine.Row(nil), o.Facts...)
	if o.Untouched != "" {
		facts = append(facts, engine.Row{Label: "Left as it was", Value: o.Untouched})
	}
	if len(facts) > 0 {
		out = append(out, "")
	}
	var rows [][]string
	for _, r := range facts {
		rows = append(rows, []string{r.Label, r.Value})
	}
	out = append(out, Grid(rows, w, s.Muted.PaddingRight(3), s.Base)...)
	for _, v := range []string{o.Why, o.Cause} {
		if v != "" {
			out = append(out, s.wrapLines(v, w-2, s.Base)...)
		}
	}
	for _, opt := range o.Options {
		out = append(out, s.wrapLines("→ "+opt, w-2, s.Muted)...)
	}
	return out
}

func (s Styles) wrapLines(text string, w int, st lipgloss.Style) []string {
	var out []string
	for _, l := range strings.Split(ansi.Wordwrap(text, max(8, w), ""), "\n") {
		out = append(out, st.Render(l))
	}
	return out
}

// Dialog is a modal box on the overlay surface, w cells wide: a rounded edge (overlays are the one place the rounded
// family is used), the title as its first line inside the box, two columns of padding. EDGE is the frame: none for
// the strong border, one colour, or several blended round the box (the erase question's amber into red). Call it
// on the canvas styles, not OnOverlay's: the edge sits on the canvas.
func (s Styles) Dialog(title string, lines []string, w int, edge ...string) string {
	o := s.OnOverlay()
	inner := max(4, w-6)
	var body []string
	if title != "" {
		body = append(body, o.Title.Render(title), "")
	}
	for _, l := range lines {
		body = append(body, strings.Split(l, "\n")...)
	}
	text := o.Ground(strings.Join(body, "\n"), inner, len(body), s.Tokens.Overlay)
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(1, 2)
	if !s.NoColor {
		st = st.BorderBackground(lipgloss.Color(s.Tokens.BG)).Background(lipgloss.Color(s.Tokens.Overlay))
		switch len(edge) {
		case 0:
			st = st.BorderForeground(lipgloss.Color(s.Tokens.BorderStrong))
		case 1:
			st = st.BorderForeground(lipgloss.Color(edge[0]))
		default:
			cols := make([]color.Color, 0, len(edge))
			for _, e := range edge {
				cols = append(cols, lipgloss.Color(e))
			}
			st = st.BorderForegroundBlend(cols...)
		}
	}
	return st.Render(text)
}

// Compose lays DIALOG over BASE (a w×h screen) centred.
func (s Styles) Compose(base, dialog string, w, h int) string {
	dw, dh := lipgloss.Width(dialog), lipgloss.Height(dialog)
	return s.ComposeAt(base, dialog, w, h, max(1, (w-dw)/2), max(1, (h-dh)/2))
}

// ComposeAt lays DIALOG over BASE with its top-left corner at x, y: Lip Gloss layers on a canvas, the result exactly w×h. What
// is behind it is dimmed. Without colour a ring of blank cells sets the two apart instead.
func (s Styles) ComposeAt(base, dialog string, w, h, x, y int) string {
	if !s.NoColor {
		canvas := lipgloss.NewCanvas(w, h)
		canvas.Compose(lipgloss.NewCompositor(lipgloss.NewLayer(s.Dim(base, w, h)), lipgloss.NewLayer(dialog).X(x).Y(y).Z(1)))
		return s.Ground(canvas.Render(), w, h, s.Tokens.BG)
	}
	dw, dh := lipgloss.Width(dialog), lipgloss.Height(dialog)
	ring := lipgloss.NewStyle().Width(dw + 2).Height(dh + 2)
	if !s.NoColor {
		ring = ring.Background(lipgloss.Color(s.Tokens.BG))
	}
	comp := lipgloss.NewCompositor(
		lipgloss.NewLayer(base).ID("base"),
		lipgloss.NewLayer(ring.Render("")).X(x-1).Y(y-1).Z(1).ID("ring"),
		lipgloss.NewLayer(dialog).X(x).Y(y).Z(2).ID("dialog"),
	)
	canvas := lipgloss.NewCanvas(w, h)
	canvas.Compose(comp)
	return s.Ground(canvas.Render(), w, h, s.Tokens.BG) // the canvas trims trailing blank cells: give them back
}
