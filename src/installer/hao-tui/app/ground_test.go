package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

func TestGroundFillsEveryCell(t *testing.T) {
	th, _ := theme.Get("hao")
	c := &Ctx{}
	c.SetTheme(th)
	in := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff0000")).Render("ab") + " cd\nwide 漢字"
	out := Ground(c, in, 12, 3, th.Tokens.BG)
	rows := strings.Split(out, "\n")
	if len(rows) != 3 {
		t.Fatalf("rows %d", len(rows))
	}
	for i, r := range rows {
		if n := ansi.StringWidth(r); n != 12 {
			t.Fatalf("row %d width %d: %q", i, n, r)
		}
	}
	if !strings.Contains(out, "48;2;16;20;23") {
		t.Fatalf("no ground colour in %q", out)
	}
}

// The palette's filter shows the terminal's real cursor just after what was typed.
func TestPaletteCursorFollowsTyping(t *testing.T) {
	m := newTest(t, ScreenHome, "hao")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	press(m, "ctrl+k", "r", "e")
	v := m.View()
	if v.Cursor == nil {
		t.Fatal("no cursor in the palette")
	}
	rows := strings.Split(ansi.Strip(v.Content), "\n")
	row := []rune(rows[v.Cursor.Y])
	if got := string(row[v.Cursor.X-2 : v.Cursor.X]); got != "re" {
		t.Fatalf("cursor at %d,%d follows %q: %q", v.Cursor.X, v.Cursor.Y, got, string(row))
	}
}

// A click on a palette row runs it: the hit layers drawn with the frame say which row is where.
func TestClickPaletteRow(t *testing.T) {
	m := newTest(t, ScreenHome, "hao")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	press(m, "ctrl+k", "r", "e", "l", "e", "a")
	content := ansi.Strip(m.View().Content)
	rows := strings.Split(content, "\n")
	y := -1
	for i, r := range rows {
		if strings.Contains(r, "Open Release") {
			y = i
		}
	}
	if y < 0 {
		t.Fatalf("no Release row:\n%s", content)
	}
	x := strings.Index(rows[y], "Open Release")
	run(m, func() tea.Msg { return tea.MouseClickMsg{X: len([]rune(rows[y][:x])) + 2, Y: y, Button: tea.MouseLeft} })
	if m.active != ScreenRelease || m.pal != nil {
		t.Fatalf("click on the row: active %d, palette open %v", m.active, m.pal != nil)
	}
}

// The sidebar (a Bubbles list) shows every screen, whichever one is open.
func TestSidebarShowsEveryScreen(t *testing.T) {
	m := newTest(t, ScreenHome, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	for _, k := range []string{"1", "9", "0"} {
		press(m, k)
		out := ansi.Strip(m.Render())
		for _, s := range m.screens {
			if !strings.Contains(out, " "+s.Title()+" ") {
				t.Fatalf("after %s the sidebar lacks %q", k, s.Title())
			}
		}
	}
}
