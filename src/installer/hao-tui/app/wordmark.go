package app

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// The wordmark: "hao" in lowercase block letters, drawn with half blocks so it is four rows tall. Its one gradient
// is the theme's glow: the only gradient text in the app (DESIGN.md).
var wordBig = []string{
	"██                          ",
	"██▀▀▀▀▄▄  ▀▀▀▀▀▀▄▄  ▄▄▀▀▀▀▄▄",
	"██    ██  ▄▄▀▀▀▀██  ██    ██",
	"▀▀    ▀▀  ▀▀▀▀▀▀▀▀    ▀▀▀▀  ",
}

var wordSmall = []string{
	"█              ",
	"█▀▀▄ ▀▀▀▄ ▄▀▀▄",
	"█  █ ▄▀▀█ █  █",
	"▀  ▀ ▀▀▀▀  ▀▀ ",
}

// gradient colours N cells along the theme's glow.
func gradient(th theme.Theme, n int) []color.Color {
	var stops []color.Color
	for _, g := range th.Glow {
		stops = append(stops, lipgloss.Color(g))
	}
	if n < 2 {
		n = 2
	}
	return lipgloss.Blend1D(n, stops...)
}

// paintRow colours each cell of ROW by its column along COLS, from offset; cells past REVEAL stay blank (the
// splash draws the wordmark in), and SHINE, when >= 0, lifts one column band toward the emphasis colour.
func paintRow(row string, cols []color.Color, bg string, bold bool, reveal int, shine float64, emphasis string, plain bool) string {
	var b strings.Builder
	i := 0
	for _, r := range row {
		ch := string(r)
		st := lipgloss.NewStyle().Background(lipgloss.Color(bg)).Bold(bold)
		if plain {
			st = lipgloss.NewStyle()
		}
		if i >= reveal || ch == " " {
			b.WriteString(st.Render(" "))
			i++
			continue
		}
		c := cols[min(i, len(cols)-1)]
		if shine >= 0 {
			d := float64(i) - shine
			if d < 0 {
				d = -d
			}
			if d < 4 {
				h := colorHex(c)
				c = lipgloss.Color(theme.Mix(h, emphasis, 0.55*(1-d/4)))
			}
		}
		if !plain {
			st = st.Foreground(c)
		}
		b.WriteString(st.Render(ch))
		i++
	}
	return b.String()
}

func colorHex(c color.Color) string {
	r, g, b, _ := c.RGBA()
	const hexd = "0123456789ABCDEF"
	out := []byte{'#', 0, 0, 0, 0, 0, 0}
	for i, v := range []uint32{r >> 8, g >> 8, b >> 8} {
		out[1+i*2], out[2+i*2] = hexd[v>>4], hexd[v&15]
	}
	return string(out)
}

// Wordmark renders the big or small wordmark. reveal is how many columns are drawn (the splash animates it);
// shine is the column of the passing highlight, or -1.
func Wordmark(c *Ctx, big bool, reveal int, shine float64) []string {
	th := c.Theme
	rows := wordSmall
	if big {
		rows = wordBig
	}
	w := ansi.StringWidth(rows[0])
	cols := gradient(th, w)
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = paintRow(r, cols, th.Tokens.BG, true, reveal, shine, th.Tokens.Emphasis, c.NoColor)
	}
	return out
}

// WordmarkWidth is the wordmark's width in cells.
func WordmarkWidth(big bool) int {
	if big {
		return ansi.StringWidth(wordBig[0])
	}
	return ansi.StringWidth(wordSmall[0])
}

// Strip is the provenance strip: W cells in the four origin colours, Golden Gate, Tahoe, OCLP, hao, in equal parts.
// fill (0..1) draws it in from the left; the splash grows it as the four layers arrive. GLYPH is the cell.
func Strip(c *Ctx, w int, fill float64, glyph string) string {
	th := c.Theme
	if w <= 0 {
		return ""
	}
	drawn := int(float64(w)*fill + 0.5)
	var b strings.Builder
	bg := lipgloss.Color(th.Tokens.BG)
	for i := 0; i < w; i++ {
		seg := min(3, i*4/w)
		st := lipgloss.NewStyle().Background(bg)
		if c.NoColor {
			st = lipgloss.NewStyle()
		}
		if i < drawn && c.NoColor {
			b.WriteString(glyph)
		} else if i < drawn {
			b.WriteString(st.Foreground(lipgloss.Color(th.Origins[seg])).Render(glyph))
		} else {
			b.WriteString(st.Render(" "))
		}
	}
	return b.String()
}

// SmallName is the header's one-cell-tall "hao" in the glow.
func SmallName(c *Ctx) string {
	th := c.Theme
	if c.NoColor {
		return lipgloss.NewStyle().Bold(true).Render("hao")
	}
	cols := gradient(th, 3)
	var b strings.Builder
	for i, r := range "hao" {
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(cols[i]).Background(lipgloss.Color(th.Tokens.BG)).Render(string(r)))
	}
	return b.String()
}
