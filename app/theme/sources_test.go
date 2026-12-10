package theme

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

var sourceNames = [4]string{"Golden Gate", "Tahoe", "OCLP", "hao"}

// near is the closest two of a theme's sources come, in OKLab, and which two.
func near(th Theme) (d float64, a, b int) {
	d = 10
	for i := range th.Origins {
		for j := i + 1; j < len(th.Origins); j++ {
			if x := Distance(th.Origins[i], th.Origins[j]); x < d {
				d, a, b = x, i, j
			}
		}
	}
	return d, a, b
}

// closeSources are the themes whose own palettes put two sources closer than 0.08 in OKLab. Their colours are kept: the
// name and the mark beside every source tell them apart. A theme listed here that no longer needs it fails, so the list
// stays true.
var closeSources = []string{
	"phosphor",  // one hue: Tahoe is its pale text green, OCLP its teal
	"amber-crt", // one hue: Golden Gate is its orange, hao its amber accent
	"kanagawa",  // Tahoe is its spring blue, hao its crystal blue accent
}

// TestSourcesStayApart guards new themes: two sources closer than 0.08 must be a known, reported case. It never asks a
// palette to change its hues.
func TestSourcesStayApart(t *testing.T) {
	for _, th := range All() {
		d, a, b := near(th)
		listed := slices.Contains(closeSources, th.ID)
		switch {
		case d < 0.08 && !listed:
			t.Errorf("%s: %s and %s are %.3f apart in OKLab; list the theme in closeSources and say so in the report", th.ID, sourceNames[a], sourceNames[b], d)
		case d >= 0.08 && listed:
			t.Errorf("%s is listed in closeSources but its nearest sources are %.3f apart", th.ID, d)
		}
	}
}

// Golden Gate's brown or orange is a source, the warning yellow a state: their distance is measured and reported, and
// the mark and the word beside each tell them apart.
func TestPrintSources(t *testing.T) {
	if !testing.Verbose() {
		t.Skip()
	}
	for _, th := range All() {
		o := th.Origins
		fmt.Printf("%-17s GG %s Tahoe %s OCLP %s hao %s |", th.ID, o[0], o[1], o[2], o[3])
		for i := range o {
			for j := i + 1; j < len(o); j++ {
				fmt.Printf(" %s-%s %.3f", sourceNames[i][:2], sourceNames[j][:2], Distance(o[i], o[j]))
			}
		}
		fmt.Printf(" | GG-warn %.3f GG-err %.3f | L", Distance(o[0], th.Tokens.Warning), Distance(o[0], th.Tokens.Error))
		for i := range o {
			l, _, _ := OkLab(o[i])
			fmt.Printf(" %.2f", l)
		}
		fmt.Println()
	}
}

// The cursor, the chosen row and the overall bar are neutral, and they read on every ground.
func TestNeutralMarksRead(t *testing.T) {
	for _, th := range All() {
		k := th.Tokens
		for _, g := range th.Grounds() {
			if c := Contrast(k.Focus, g); c < 4.5 {
				t.Errorf("%s: the cursor %s on %s is %.2f:1", th.ID, k.Focus, g, c)
			}
			if k.Focus == k.Accent {
				t.Errorf("%s: the cursor has the accent's colour", th.ID)
			}
		}
		if c := Contrast(k.Text, k.Border); c < 3 {
			t.Errorf("%s: the overall bar's fill %s against its track %s is %.2f:1", th.ID, k.Text, k.Border, c)
		}
		if c := Contrast(k.Focus, k.Selection); c < 3 {
			t.Errorf("%s: the cursor beside the chosen row's fill is %.2f:1", th.ID, c)
		}
	}
}

// TestSheet writes every theme's colours side by side to $THEME_SHEET, in ANSI, for a picture: the four sources on their
// own canvas, a brick of each with its dark text, the three states with their marks, the three inks and the main action.
func TestSheet(t *testing.T) {
	path := os.Getenv("THEME_SHEET")
	if path == "" {
		t.Skip()
	}
	var b strings.Builder
	for _, th := range All() {
		k := th.Tokens
		bg := lipgloss.NewStyle().Background(lipgloss.Color(k.BG))
		on := func(fg string) lipgloss.Style { return bg.Foreground(lipgloss.Color(fg)) }
		row := on(k.Text).Bold(true).Render(fmt.Sprintf(" %-17s", th.Name))
		for i, o := range th.Origins {
			row += on(o).Render(" ■ ") + on(k.Text).Render(fmt.Sprintf("%-12s", sourceNames[i]))
		}
		for i := range th.Origins {
			fill, dark, _, _ := th.Brick(i, false)
			row += bg.Render(" ") + lipgloss.NewStyle().Background(lipgloss.Color(fill)).Foreground(lipgloss.Color(dark)).Render(" "+sourceNames[i][:2]+" ")
		}
		row += on(k.Success).Render("   ✓ done") + on(k.Warning).Render("  ! warning") + on(k.Error).Bold(true).Render("  ✗ failed")
		row += on(k.Emphasis).Bold(true).Render("   bright") + on(k.Text).Render("  normal") + on(k.Muted).Render("  quiet")
		row += bg.Render("   ") + lipgloss.NewStyle().Background(lipgloss.Color(k.Accent)).Foreground(lipgloss.Color(k.OnAccent)).Bold(true).Render(" enter ") + bg.Render(" ")
		b.WriteString(row + "\n" + bg.Render(strings.Repeat(" ", lipgloss.Width(row))) + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
