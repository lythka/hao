package app

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/bubbles/v2/paginator"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// Themes is the gallery: every theme drawn as a small working screen in its own colours, not as swatches.
// enter applies one and keeps it for next time.
type Themes struct {
	sel   int
	cols  int
	pager paginator.Model
}

func NewThemes() *Themes {
	p := paginator.New()
	p.Type = paginator.Dots
	return &Themes{pager: p}
}

func (t *Themes) Title() string       { return "Themes" }
func (t *Themes) Typing() bool        { return false }
func (t *Themes) Animating() bool     { return false }
func (t *Themes) Init(c *Ctx) tea.Cmd { t.sel = theme.Index(c.Theme.ID); return nil }

func (t *Themes) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	n := len(theme.All())
	cols := max(1, t.cols)
	switch k.String() {
	case "left", "h":
		t.sel = max(0, t.sel-1)
	case "right", "l":
		t.sel = min(n-1, t.sel+1)
	case "up", "k":
		t.sel = max(0, t.sel-cols)
	case "down", "j":
		t.sel = min(n-1, t.sel+cols)
	case "enter", "space":
		th := theme.All()[t.sel]
		return tea.Batch(func() tea.Msg { return ThemeMsg{ID: th.ID, Save: true} }, Toast("ok", "theme: "+th.Name+", kept for next time"))
	}
	return nil
}

func (t *Themes) Hints(c *Ctx) []style.Hint {
	return []style.Hint{{Keys: "←↑↓→", Action: "move"}, {Keys: "enter", Action: "use this theme", Weight: 1}, {Keys: "ctrl+t", Action: "quick switch", Weight: 3},
		{Keys: "esc", Action: "sidebar", Weight: 4}}
}

const cardW, cardH = 34, 9

func (t *Themes) View(c *Ctx, w, h int) []string {
	s := c.S
	all := theme.All()
	out := []string{"", s.Title.Render("Themes") + s.Muted.Render(fmt.Sprintf("   %d, all dark · %s in use", len(all), c.Theme.Name))}
	out = append(out, s.Muted.Render("Text at 10:1, labels at 6.5:1, on every surface of every theme."), "")
	t.cols = max(1, (w+2)/(cardW+2))
	rows := max(1, (h-len(out)-2)/(cardH+1))
	per := t.cols * rows
	t.pager.PerPage = per
	t.pager.SetTotalPages(len(all))
	t.pager.Page = t.sel / per
	t.pager.ActiveDot = s.Focus.Render("•")
	t.pager.InactiveDot = s.Muted.Render("•")
	first := t.pager.Page * per
	for r := 0; r < rows; r++ {
		var cards [][]string
		for col := 0; col < t.cols; col++ {
			i := first + r*t.cols + col
			if i >= len(all) {
				break
			}
			cards = append(cards, card(c, all[i], i == t.sel, all[i].ID == c.Theme.ID))
		}
		if len(cards) == 0 {
			break
		}
		for line := 0; line < cardH; line++ {
			row := ""
			for _, cd := range cards {
				row += cd[line] + s.Base.Render("  ")
			}
			out = append(out, row)
		}
		out = append(out, "")
	}
	if t.pager.TotalPages > 1 {
		out = append(out, center(t.pager.View(), min(w, t.cols*(cardW+2)), s.Base))
	}
	return out
}

// card draws a theme as a tiny app screen in its own colours: its name and origins, a selected row, a done step,
// a progress bar and the erase colour, inside a frame that is the accent when the card is selected.
func card(c *Ctx, th theme.Theme, selected, inUse bool) []string {
	k := th.Tokens
	ink := func(fg, bg string) lipgloss.Style {
		if c.NoColor {
			return lipgloss.NewStyle()
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color(fg)).Background(lipgloss.Color(bg))
	}
	bg := k.BG
	in := cardW - 2
	line := func(parts ...string) string {
		l := strings.Join(parts, "")
		if n := ansi.StringWidth(l); n < in {
			l += ink(k.Text, bg).Render(strings.Repeat(" ", in-n))
		}
		return ansi.Truncate(l, in, "")
	}
	sw := ""
	for _, o := range th.Origins {
		sw += ink(o, bg).Render("■")
	}
	name := th.Name
	if inUse {
		name += " ✓"
	}
	tag := ""
	g := c.S.Bar(14, 9.0/14, th.Track, th.Tokens.BG, th.Tokens.Accent, th.Glow[len(th.Glow)-1])
	rows := []string{
		line(ink(k.Emphasis, bg).Bold(true).Render(" "+name), ink(k.Muted, bg).Render(tag)),
		line(ink(k.Text, bg).Render(" "), sw, ink(k.Muted, bg).Render("  "+string(th.Kind))),
		line(ink(k.Accent, k.Selection).Render(" ▌"), ink(k.OnSelection, k.Selection).Bold(true).Render(fmt.Sprintf("%-*s", in-2, "MacBookPro9,2 · proven"))),
		line(ink(k.Muted, bg).Render("   MacBookAir5,2  composed")),
		line(ink(k.Success, bg).Render(" ✓ "), ink(k.Text, bg).Render("download  "), ink(k.Warning, bg).Render("! "), ink(k.Text, bg).Render("erase disk4")),
		line(ink(k.Text, bg).Render(" "), g, ink(k.Muted, bg).Render(" 64%  "), ink(k.Error, bg).Render("✗ stop")),
		line(ink(k.OnAccent, k.Accent).Bold(true).Render(" enter "), ink(k.Muted, bg).Render(" make installer")),
	}
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder())
	switch {
	case c.NoColor && selected:
		st = st.Border(lipgloss.ThickBorder())
	case selected: // the chosen card's frame runs through that theme's own glow and back
		cols := []color.Color{lipgloss.Color(th.Tokens.Accent)}
		for _, g := range th.Glow[1:] {
			cols = append(cols, lipgloss.Color(g))
		}
		cols = append(cols, lipgloss.Color(th.Tokens.Accent))
		st = st.BorderForegroundBlend(cols...).BorderBackground(lipgloss.Color(c.Theme.Tokens.BG))
	case !c.NoColor:
		st = st.BorderForeground(lipgloss.Color(k.Border)).BorderBackground(lipgloss.Color(c.Theme.Tokens.BG))
	}
	return strings.Split(st.Render(strings.Join(rows, "\n")), "\n")
}
