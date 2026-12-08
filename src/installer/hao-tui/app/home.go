package app

import (
	"fmt"
	"strings"

	lglist "charm.land/lipgloss/v2/list"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Home is the first screen: the wordmark and the one thing hao makes, four facts as tiles (this Mac, the release,
// the image, the time), the image as composed, and the actions. No paragraphs: every line is a fact or an action.
type Home struct {
	sel  int
	grow Spring
}

func NewHome() *Home { return &Home{grow: NewSpring(0)} }

func (h *Home) Title() string       { return "Home" }
func (h *Home) Init(c *Ctx) tea.Cmd { h.grow.Aim(1, c.Motion); return nil }
func (h *Home) Typing() bool        { return false }
func (h *Home) Animating() bool     { return h.grow.Pos != h.grow.To }

var homeActions = []struct {
	key, text, note string
	screen          int
}{
	{"enter", "Make the USB installer", "erases only after you type the drive's name", ScreenInstaller},
	{"i", "Choose what the image contains", "packs, extras, the Mac it is for", ScreenImage},
	{"c", "Check this Mac", "macOS, space, downloads, network", ScreenCheck},
	{"r", "See what the release installs", "packs, recipes, every file and its sha256", ScreenRelease},
}

func (h *Home) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case animMsg:
		h.grow.Step(c.Motion)
	case tea.KeyPressMsg:
		switch msg.String() {
		case "up", "k":
			h.sel = max(0, h.sel-1)
		case "down", "j":
			h.sel = min(len(homeActions)-1, h.sel+1)
		case "enter", "space":
			return Go(homeActions[h.sel].screen)
		case "i":
			return Go(ScreenImage)
		case "c":
			return Go(ScreenCheck)
		case "r":
			return Go(ScreenRelease)
		case "m":
			return Go(ScreenInstaller)
		}
	}
	return nil
}

func (h *Home) Hints(c *Ctx) []style.Hint {
	a := homeActions[h.sel]
	return []style.Hint{{Keys: "↑↓", Action: "choose"}, {Keys: "enter", Action: strings.ToLower(a.text[:1]) + a.text[1:], Weight: 1},
		{Keys: "i c r", Action: "jump", Weight: 3}}
}

func (h *Home) View(c *Ctx, w, hh int) []string {
	s := c.S
	r := c.Release
	out := []string{""}

	// The hero: the wordmark with the strip, and beside it what hao makes and the primary action.
	mark := append(Wordmark(c, true, 99, -1), Strip(c, WordmarkWidth(true), h.grow.Pos, stripGlyph(s)))
	right := []string{s.Title.Render("macOS 27 on your Intel Mac")}
	parts := []string{"Golden Gate"}
	if r != nil { // the four sources, broken only between them on a narrow screen
		parts = []string{"Golden Gate " + strings.TrimPrefix(c.Data.MacOSName(r.GoldenBuild), "macOS ") + "  ·", "Intel drivers from Tahoe " + r.DonorBuild + "  ·", "OCLP  ·", "hao"}
	}
	for i, p := range parts {
		parts[i] = s.Base.Render(p)
	}
	lw := w
	if w >= 96 {
		lw = w - WordmarkWidth(true) - 4
	}
	right = append(right, wrapParts(c, parts, max(20, lw))...)
	right = append(right, "")
	right = append(right, s.Action.Render(" enter ")+s.Base.Render("  ")+s.Title.Render("Make the USB installer")+s.Muted.Render(h.minutes(c)))
	if w >= 96 {
		ww := WordmarkWidth(true)
		out = append(out, Columns(c, 4, []int{ww, w - ww - 4}, mark, append([]string{""}, right...))...)
	} else {
		out = append(out, right...)
	}
	out = append(out, "")

	// Four facts as tiles.
	tiles := h.tiles(c)
	n := 4
	if w < 100 {
		n = 2
	}
	tw := Split(w, n, 2)
	for i := 0; i < len(tiles); i += n {
		var row [][]string
		for j := 0; j < n && i+j < len(tiles); j++ {
			t := tiles[i+j]
			row = append(row, Tile(c, t[0], t[1], t[2], t[3], tw[j]))
		}
		out = append(out, Columns(c, 2, tw[:len(row)], row...)...)
		out = append(out, "")
	}

	// The image as composed, and the actions.
	room := hh - len(out)
	if room < 8 {
		return out
	}
	if w >= 100 {
		ws := Ratio(w, 2, 55, 45)
		img, act := h.imageRows(c, ws[0]-4), h.actionRows(c, ws[1]-4)
		ph := min(room, max(len(img), len(act))+3) // both end on the same row
		out = append(out, Columns(c, 2, ws,
			Panel(c, "Your image", "i changes it", img, ws[0], ph),
			Panel(c, "Start", "", act, ws[1], ph))...)
	} else {
		out = append(out, Panel(c, "Start", "", h.actionRows(c, w-4), w, 0)...)
	}
	return out
}

func (h *Home) minutes(c *Ctx) string {
	if c.Release == nil {
		return ""
	}
	if m := c.Data.Minutes(c.Release); m > 0 {
		return fmt.Sprintf("   about %d minutes", m)
	}
	return ""
}

// tiles are [label, value, status, state].
func (h *Home) tiles(c *Ctx) [][4]string {
	r := c.Release
	chip := "Apple silicon"
	if c.Mac.Intel {
		chip = "Intel"
	}
	space, spaceState := gb(c.Mac.FreeBytes)+" free", "ok"
	if need := engine.Peak(r, c.Cache, c.Top); need > 0 {
		space = fmt.Sprintf("needs %d of %s free", (need+999_999_999)/1_000_000_000, gb(c.Mac.FreeBytes))
		if c.Mac.FreeBytes > 0 && c.Mac.FreeBytes < need {
			spaceState = "fail"
		}
	}
	out := [][4]string{{"This Mac", "macOS " + c.Mac.MacOS + " · " + chip, space, spaceState}}
	if r != nil {
		sig, st := "signed", "ok"
		if !r.Signed() {
			sig, st = "not signed", "warn"
		}
		out = append(out, [4]string{"Release", r.Version, r.Channel + " · " + sig, st})
	}
	if k := c.Comp; k != nil {
		recipes, _, _, unproven := k.Stats()
		st, value := "ok", k.Model.ID+" · proven"
		if unproven > 0 {
			st, value = "warn", fmt.Sprintf("%s · %d unproven", k.Model.ID, unproven)
		}
		out = append(out, [4]string{"Image", value, fmt.Sprintf("%d packs · %d recipes", len(k.Chosen()), recipes), st})
	}
	if r != nil {
		if p, ok := engine.PlanSpace(r, c.Cache, c.Top); ok && c.Data.Minutes(r) > 0 {
			out = append(out, [4]string{"Time", fmt.Sprintf("about %d min", c.Data.Minutes(r)), "after " + gb(p.FetchBytes) + " of downloads", ""})
		}
	}
	return out
}

// imageRows is the composed image: the Mac's hardware it covers and its files by origin.
func (h *Home) imageRows(c *Ctx, w int) []string { return imageSummary(c, w, h.grow.Pos) }

// imageSummary is the composed image as panel rows: the Mac, the hardware its packs cover, files by origin, packs.
func imageSummary(c *Ctx, w int, grow float64) []string {
	p := c.On()
	s := p.S
	k := c.Comp
	if k == nil {
		return []string{s.Muted.Render("No packs found.")}
	}
	name := k.Model.Name
	if name == "" {
		name = k.Model.ID
	}
	out := []string{s.Base.Render(ansi.Truncate(name, w, "…")), ""}
	// The hardware the image covers, as a Lip Gloss list whose enumerator is each item's verdict.
	kept, deferred := k.Coverage()
	var items []any
	var marks []string
	for _, hw := range kept {
		items, marks = append(items, s.Base.Render(hwName(hw))), append(marks, glyph(s, engine.OK))
	}
	for _, hw := range deferred {
		items, marks = append(items, s.Base.Render(hwName(hw))+s.Muted.Render("  "+Without(hw))), append(marks, glyph(s, engine.Fail))
	}
	if len(items) > 0 {
		hw := lglist.New(items...).Enumerator(func(_ lglist.Items, i int) string { return marks[i] })
		out = append(out, strings.Split(hw.String(), "\n")...)
	}
	_, files, origins, _ := k.Stats()
	var b [5]int64
	for i, n := range origins {
		b[i] = int64(n)
	}
	out = append(out, "", s.Muted.Render(fmt.Sprintf("%d files the recipes install, by source", files)), originCells(p, b, w, grow))
	var legend []string
	for i, n := range origins {
		if n > 0 && i < 4 {
			legend = append(legend, ink(p, originColor(p, i)).Render("■")+s.Base.Render(fmt.Sprintf(" %s %d", engine.OriginNames[i], n)))
		}
	}
	out = append(out, wrapParts(p, legend, w)...)
	var chips []string
	for _, n := range k.Chosen() {
		chips = append(chips, s.Base.Render(n))
	}
	out = append(out, "", s.Muted.Render("Packs"))
	return append(out, wrapParts(p, chips, w)...)
}

// gb is a size in whole gigabytes past 100, one decimal below: the short form tiles use.
func gb(n int64) string {
	if n >= 100e9 {
		return fmt.Sprintf("%d GB", n/1e9)
	}
	return engine.HumanSize(n)
}

// actionRows are the four things to do from here, the focused one filled.
func (h *Home) actionRows(c *Ctx, w int) []string {
	p := c.On()
	s := p.S
	var out []string
	for i, a := range homeActions {
		key := fmt.Sprintf(" %-5s ", a.key)
		if i == h.sel {
			out = append(out, s.Action.Render(key)+s.Base.Render("  ")+s.Title.Render(a.text))
		} else {
			out = append(out, s.Key.Render(key)+s.Base.Render("  ")+s.Base.Render(a.text))
		}
		out = append(out, s.Base.Render("         ")+s.Muted.Render(ansi.Truncate(a.note, max(4, w-9), "…")))
		if i < len(homeActions)-1 {
			out = append(out, "")
		}
	}
	return out
}

// OriginBar is a stacked bar of bytes by origin with a legend, for the release's downloads.
func OriginBar(c *Ctx, b [5]int64, w int, grow float64, title, note string) []string {
	s := c.S
	var total int64
	for _, v := range b {
		total += v
	}
	if total == 0 || w < 20 {
		return nil
	}
	head := s.Title.Render(title) + s.Muted.Render("  "+engine.HumanSize(total)+" of pinned files, each checked by its sha256")
	var legend []string
	for i, v := range b {
		if v > 0 {
			legend = append(legend, ink(c, originColor(c, i)).Render("■")+s.Base.Render(" "+engine.OriginNames[i]+" ")+s.Muted.Render(engine.HumanSize(v)))
		}
	}
	out := append([]string{head, originCells(c, b, w, grow)}, wrapParts(c, legend, w)...)
	if note != "" {
		out = append(out, wrap(note, w, s.Muted)...)
	}
	return out
}

func countPacks(r *engine.Release) int {
	n := 0
	for _, p := range r.Packs {
		if len(p.Recipes) > 0 {
			n++
		}
	}
	return n
}

// fetchNote names the files read in place: they are not downloaded, and the build reads only the parts it needs.
func fetchNote(c *Ctx) string {
	var parts []string
	for _, d := range engine.Streamed(c.Release) {
		name := map[int]string{engine.OriginGoldenGate: "the Golden Gate restore image", engine.OriginTahoe: "the macOS Tahoe installer"}[engine.OriginOf(d.Row)]
		if name == "" {
			name = d.Name
		}
		parts = append(parts, name+" ("+engine.HumanSize(d.Size)+")")
	}
	if len(parts) == 0 {
		return ""
	}
	return "That is not macOS: the system is read in place as the build runs, from " + strings.Join(parts, " and ") +
		", never downloaded whole."
}
