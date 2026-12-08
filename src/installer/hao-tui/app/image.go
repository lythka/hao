package app

import (
	"fmt"
	"sort"
	"strings"

	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Image is the composer: which Mac the image is for, and which packs go into it. Every change recomputes the
// image at once (recipes, files by origin, the Mac's hardware it covers, what is unproven); s saves the choice as a
// profile file that hao create-installer --profile reads.
type Image struct {
	sel     int // the focused pack, an index into the catalog
	col     int // 0 packs, 1 recipes
	rsel    int
	picking bool
	macs    list.Model // the Mac chooser: a Bubbles list over OCLP's model table, fuzzy-filtered as you type
	grow    Spring
}

func NewImage() *Image { return &Image{grow: NewSpring(0)} }

func (im *Image) Title() string { return "Configure" }

// Panes: the packs, then the recipes of the pack the cursor is on.
func (im *Image) Panes() int { return 2 }
func (im *Image) Pane() int  { return im.col }
func (im *Image) SetPane(c *Ctx, i int) {
	if i == 1 && c.Comp != nil {
		if packs := im.packs(c); im.sel < len(packs) && len(packs[im.sel].Recipes) == 0 {
			i = 0 // a pack without recipes has no second pane
		}
	}
	im.col = i
}
func (im *Image) Typing() bool        { return im.picking }
func (im *Image) Animating() bool     { return im.grow.Pos != im.grow.To }
func (im *Image) AtStart() bool       { return !im.picking && im.col == 0 }
func (im *Image) Init(c *Ctx) tea.Cmd { im.grow.Aim(1, c.Motion); return nil }

// packs is the catalog in display order: by group, then name.
func (im *Image) packs(c *Ctx) []*engine.PackInfo {
	out := append([]*engine.PackInfo{}, c.Comp.Cat.Packs...)
	sort.SliceStable(out, func(i, j int) bool {
		gi, gj := groupRank(c.Comp, out[i]), groupRank(c.Comp, out[j])
		if gi != gj {
			return gi < gj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

var groupNames = []string{"System", "Model files, choose one", "This Mac's hardware", "Extras, by choice", "Not in the image"}

func groupRank(k *Composition, p *engine.PackInfo) int {
	switch lock := k.Lock(p); {
	case lock == "part of the USB installer, not the image" || p.Layer == "dev":
		return 4
	case p.Layer == "os" && !p.OptIn:
		return 0
	case p.Kind == "model":
		return 1
	case p.OptIn:
		return 3
	}
	return 2
}

func (im *Image) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	k := c.Comp
	if k == nil {
		return nil
	}
	switch msg := msg.(type) {
	case animMsg:
		im.grow.Step(c.Motion)
		return nil
	case tea.KeyPressMsg:
		if im.picking {
			return im.pickKey(c, msg)
		}
		packs := im.packs(c)
		switch msg.String() {
		case "up", "k":
			if im.col == 0 {
				im.sel = max(0, im.sel-1)
				im.rsel = 0
			} else {
				im.rsel = max(0, im.rsel-1)
			}
		case "down", "j":
			if im.col == 0 {
				im.sel = min(len(packs)-1, im.sel+1)
				im.rsel = 0
			} else {
				im.rsel = min(len(packs[im.sel].Recipes)-1, im.rsel+1)
			}
		case "right", "l":
			if len(packs[im.sel].Recipes) > 0 {
				im.col = 1
			}
		case "left", "h":
			im.col = 0
		case "esc":
			if im.col == 1 {
				im.col = 0
				return func() tea.Msg { return nil }
			}
		case "space", "enter", "x":
			p := packs[im.sel]
			if p.Available() && len(p.Recipes) == 0 && len(p.Covers) == 0 {
				return Toast("warn", p.Name+": no recipes in this release")
			}
			if why := k.Toggle(p.Name); why != "" {
				return Toast("warn", p.Name+": "+why)
			}
			im.grow.Pos = 0.6 // the bars settle again on the new numbers
			im.grow.Aim(1, c.Motion)
			state := "removed"
			if k.On[p.Name] {
				state = "added"
			}
			return Toast("ok", p.Name+" "+state)
		case "m":
			var items []list.Item
			for _, m := range c.Comp.Models {
				id := m.ID
				items = append(items, command{title: fmt.Sprintf("%-16s %s", m.ID, m.Name), run: func() tea.Cmd {
					c.Comp.SetModel(id)
					im.sel, im.rsel, im.col = 0, 0, 0
					return Toast("ok", "image for "+id+": the packs its hardware detects")
				}})
				if m.ID == k.Model.ID {
					defer im.macs.Select(len(items) - 1)
				}
			}
			im.picking = true
			im.macs = newCommandList(c, items)
			im.macs.FilterInput.Placeholder = "MacBookAir5,2 or 2012"
			im.macs.SetFilterState(list.Filtering)
			return im.macs.FilterInput.Focus()
		case "r":
			k.Reset()
			return Toast("ok", "back to the packs "+k.Model.ID+" detects")
		case "s":
			path, err := k.Save()
			if err != nil {
				return Toast("fail", "the profile could not be saved: "+err.Error())
			}
			return Toast("ok", "saved "+tildePath(path))
		}
	}
	if im.picking { // the filter's matches arrive as a message
		var cmd tea.Cmd
		im.macs, cmd = im.macs.Update(msg)
		return cmd
	}
	return nil
}

func (im *Image) pickKey(c *Ctx, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		im.picking = false
		return func() tea.Msg { return nil }
	case "up":
		im.macs.CursorUp()
		return nil
	case "down":
		im.macs.CursorDown()
		return nil
	case "enter":
		im.picking = false
		if it, ok := im.macs.SelectedItem().(command); ok {
			return it.run()
		}
		return nil
	}
	return filterKey(&im.macs, k)
}

func (im *Image) Hints(c *Ctx) []style.Hint {
	if im.picking {
		return []style.Hint{{Keys: "type", Action: "filter"}, {Keys: "↑↓", Action: "move", Weight: 1}, {Keys: "enter", Action: "choose", Weight: 2}, {Keys: "esc", Action: "keep", Weight: 3}}
	}
	return []style.Hint{{Keys: "space", Action: "add/remove"}, {Keys: "→", Action: "recipes", Weight: 1}, {Keys: "m", Action: "Mac", Weight: 2},
		{Keys: "s", Action: "save profile", Weight: 3}, {Keys: "r", Action: "reset", Weight: 4}}
}

func (im *Image) View(c *Ctx, w, h int) []string {
	k := c.Comp
	s := c.S
	if k == nil || len(k.Cat.Packs) == 0 {
		return []string{"", s.Title.Render("Image"), s.Base.Render("No packs found: run hao-tui from a hao tree or beside its release.")}
	}
	recipes, files, origins, unproven := k.Stats()
	// The head: the Mac, and the image in four numbers.
	name := k.Model.Name
	if name == "" {
		name = k.Model.ID
	}
	head := []string{""}
	proven := glyph(s, engine.OK) + s.Success.Render(" proven")
	if unproven > 0 {
		proven = glyph(s, engine.Warn) + s.Warning.Render(fmt.Sprintf(" %d %s not proven on it", unproven, plural(unproven, "pack", "packs")))
	}
	head = append(head, s.Muted.Render("Image for  ")+s.Title.Render(name)+s.Base.Render("  ")+s.Key.Render(k.Model.ID)+s.Base.Render("   ")+proven)
	saved := s.Muted.Render("not saved: s saves it as a profile")
	if k.Saved != "" {
		saved = glyph(s, engine.OK) + s.Base.Render(" hao create-installer --profile "+tildePath(k.Saved))
	}
	head = append(head, saved, "")

	wide := w >= 128
	var widths []int
	if wide {
		widths = Ratio(w, 2, 30, 44, 36)
	} else {
		widths = Ratio(w, 2, 44, 56)
	}
	bodyH := h - len(head)
	left := Panel(c, "Packs", fmt.Sprintf("%d of %d", len(k.Chosen()), len(k.Cat.Packs)), im.packRows(c, widths[0]-4, bodyH-4), widths[0], bodyH)
	summary := Panel(c, "This image", "", im.summaryRows(c, widths[len(widths)-1]-4, recipes, files, origins), widths[len(widths)-1], 0)
	var cols [][]string
	if wide {
		detail := Panel(c, im.detailTitle(c), im.detailMeta(c), im.detailRows(c, widths[1]-4, bodyH-4), widths[1], bodyH)
		summary = Panel(c, "This image", "", im.summaryRows(c, widths[2]-4, recipes, files, origins), widths[2], bodyH)
		cols = [][]string{left, detail, summary}
	} else {
		dh := max(0, bodyH-len(summary)-1)
		right := append(append([]string{}, summary...), "")
		right = append(right, Panel(c, im.detailTitle(c), im.detailMeta(c), im.detailRows(c, widths[1]-4, dh-4), widths[1], dh)...)
		cols = [][]string{left, right}
	}
	out := append(head, Columns(c, 2, widths, cols...)...)
	if im.picking {
		base := strings.Join(box(out, w, h, s.Base), "\n")
		return strings.Split(Compose(c, base, im.picker(c, min(72, w-8), min(22, h-6)), w, h), "\n")
	}
	return out
}

// packRows is the pack list in groups: the system, this Mac's hardware, extras, and what is never in the image.
func (im *Image) packRows(c *Ctx, w, room int) []string {
	p := c.On()
	s := p.S
	k := c.Comp
	group := func(pk *engine.PackInfo) string { return groupNames[groupRank(k, pk)] }
	var rows []string
	selRow := 0
	last := ""
	for i, pk := range im.packs(c) {
		if g := group(pk); g != last {
			if last != "" {
				rows = append(rows, "")
			}
			rows = append(rows, s.Muted.Render(g))
			last = g
		}
		lock := k.Lock(pk)
		box := s.Muted.Render("□")
		switch {
		case k.On[pk.Name] && lock != "":
			box = s.Base.Render("■")
		case k.On[pk.Name]:
			box = s.Focus.Render("■")
		case lock != "":
			box = s.Muted.Render("·")
		}
		n := 0
		for _, r := range pk.Recipes {
			if k.Installs(pk, r) {
				n++
			}
		}
		count := fmt.Sprintf("%2d", n)
		mark := " "
		if k.On[pk.Name] && !pk.Proven(k.Model.ID) {
			mark = "!"
		}
		nameW := max(6, w-8)
		label := pk.Name
		st := s.Base
		if lock != "" && !k.On[pk.Name] {
			st = s.Muted
		}
		line := box + s.Base.Render(" ") + st.Render(fmt.Sprintf("%-*s", nameW, ansi.Truncate(label, nameW, "…"))) + s.Muted.Render(count)
		if mark == "!" {
			line += s.Warning.Render(" !")
		}
		if i == im.sel {
			sel := s.Selected
			if im.col != 0 {
				sel = s.Base.Bold(true)
			}
			line = s.Focus.Render(s.Glyphs.Focus) + sel.Render(fit(ansi.Strip(line), w-1, sel))
			selRow = len(rows)
		} else {
			line = s.Base.Render(" ") + line
		}
		rows = append(rows, line)
	}
	// Keep the focused row in view.
	if room > 0 && len(rows) > room {
		start := min(max(0, selRow-room/2), len(rows)-room)
		rows = rows[start : start+room]
	}
	return rows
}

func (im *Image) focused(c *Ctx) *engine.PackInfo {
	return im.packs(c)[min(im.sel, len(c.Comp.Cat.Packs)-1)]
}

func (im *Image) detailTitle(c *Ctx) string { return im.focused(c).Name }

func (im *Image) detailMeta(c *Ctx) string {
	pk := im.focused(c)
	k := c.Comp
	switch {
	case k.Lock(pk) != "":
		return "fixed"
	case k.On[pk.Name]:
		return "in the image"
	}
	return "not in the image"
}

// detailRows is the focused pack: what it is, why it is fixed when it is, and its recipes with what each does.
func (im *Image) detailRows(c *Ctx, w, room int) []string {
	p := c.On()
	s := p.S
	k := c.Comp
	pk := im.focused(c)
	var out []string
	if pk.Description != "" {
		out = append(out, wrap(firstSentence(pk.Description), w, s.Base)...)
	}
	facts := []string{}
	if pk.Kind != "" {
		facts = append(facts, pk.Kind)
	}
	switch {
	case pk.OptIn:
		facts = append(facts, "by choice")
	case pk.Detected(k.Mac()):
		facts = append(facts, "detected on this Mac")
	}
	if len(pk.ProvenOn) > 0 {
		facts = append(facts, "proven on "+strings.Join(pk.ProvenOn, ", "))
	} else {
		facts = append(facts, "not proven on any Mac yet")
	}
	out = append(out, s.Muted.Render(strings.Join(facts, " · ")))
	if why := k.Lock(pk); why != "" {
		out = append(out, glyph(s, engine.Info)+s.Base.Render(" Fixed: "+why))
	}
	out = append(out, "")
	if len(pk.Recipes) == 0 {
		return append(out, s.Muted.Render("No recipes in this release."))
	}
	nameW := 0
	for _, r := range pk.Recipes {
		nameW = max(nameW, ansi.StringWidth(r.Name))
	}
	nameW = min(nameW, max(12, w-2-11-10))
	for i, r := range pk.Recipes {
		status := r.Status
		if status == "" {
			status = "recipe"
		}
		stSt := s.Muted
		switch r.Status {
		case "experiment", "unfinished":
			stSt = s.Warning
		case "dev", "diagnostic":
			stSt = s.Info
		}
		name := ansi.Truncate(r.Name, nameW, "…")
		line := s.Base.Render(fmt.Sprintf("%-*s ", nameW, name)) + stSt.Render(fmt.Sprintf("%-10s", status))
		if r.Files > 0 {
			line += s.Muted.Render(fmt.Sprintf(" %3d files", r.Files))
		}
		switch {
		case !r.InRelease:
			line = s.Muted.Render(fmt.Sprintf("%-*s not in this release", nameW, name))
		case !k.Installs(pk, r):
			line = s.Muted.Render(fmt.Sprintf("%-*s not built by this release", nameW, name))
		}
		if im.col == 1 && i == im.rsel {
			line = s.Focus.Render(s.Glyphs.Focus) + s.Selected.Render(fit(" "+ansi.Strip(line), w-1, s.Selected))
		} else {
			line = s.Base.Render("  ") + line
		}
		out = append(out, line)
	}
	if im.col == 1 && im.rsel < len(pk.Recipes) {
		r := pk.Recipes[im.rsel]
		out = append(out, "")
		if r.Summary != "" {
			out = append(out, wrap(r.Summary, w, s.Base)...)
		}
		if r.Digest != "" {
			out = append(out, s.Muted.Render("digest "+r.Digest[:min(16, len(r.Digest))]))
		}
		if r.Variant != "" {
			out = append(out, s.Muted.Render("variant "+r.Variant+" · replaces "+r.Replaces))
		}
		if r.Optional != "" {
			out = append(out, s.Muted.Render("optional: needs the "+r.Optional+" inputs"))
		}
	}
	if room > 0 && len(out) > room {
		out = out[:room]
	}
	return out
}

// summaryRows is the image as chosen: three numbers, files by origin, the hardware it covers.
func (im *Image) summaryRows(c *Ctx, w, recipes, files int, origins [5]int) []string {
	p := c.On()
	s := p.S
	k := c.Comp
	var out []string
	nums := []string{
		s.Title.Render(fmt.Sprintf("%d", len(k.Chosen()))) + s.Muted.Render(" packs"),
		s.Title.Render(fmt.Sprintf("%d", recipes)) + s.Muted.Render(" recipes"),
		s.Title.Render(fmt.Sprintf("%d", files)) + s.Muted.Render(" files"),
	}
	out = append(out, strings.Join(nums, s.Base.Render("   ")), "")
	// Files by origin: the provenance strip with this image's own numbers.
	var b [5]int64
	for i, n := range origins {
		b[i] = int64(n)
	}
	out = append(out, s.Muted.Render("Files the recipes install, by source"))
	out = append(out, originCells(p, b, w, im.grow.Pos))
	var legend []string
	for i, n := range origins {
		if n == 0 || i == engine.OriginTools {
			continue
		}
		legend = append(legend, ink(p, originColor(p, i)).Render("■")+s.Base.Render(fmt.Sprintf(" %s %d", engine.OriginNames[i], n)))
	}
	out = append(out, wrapParts(p, legend, w)...)
	out = append(out, "", s.Muted.Render("On "+k.Model.ID))
	kept, deferred := k.Coverage()
	for _, hw := range kept {
		out = append(out, glyph(s, engine.OK)+s.Base.Render(" "+hwName(hw)))
	}
	for _, hw := range deferred {
		out = append(out, glyph(s, engine.Fail)+s.Base.Render(" "+hwName(hw)))
		out = append(out, s.Muted.Render("  "+Without(hw)))
	}
	if len(kept)+len(deferred) == 0 {
		out = append(out, s.Muted.Render("software graphics: no OCLP hardware items"))
	}
	return out
}

func hwName(h engine.Hardware) string {
	if _, after, ok := strings.Cut(h.Name, ": "); ok {
		return after
	}
	return h.Name
}

// picker is the Mac chooser: every Intel Mac in OCLP's model table, filtered as you type.
func (im *Image) picker(c *Ctx, w, h int) string {
	im.macs.SetSize(w-6, max(3, h-6))
	lines := GroundLines(c, im.macs.View(), w-6, im.macs.Height()+1, c.Theme.Tokens.Overlay)
	if len(im.macs.VisibleItems()) == 0 {
		lines = append(lines, c.S.OnOverlay().Muted.Render("No Mac matches. OCLP's table holds every Intel Mac it supports."))
	}
	return Dialog(c, fmt.Sprintf("Which Mac?  %d of %d", len(im.macs.VisibleItems()), len(c.Comp.Models)), lines, w, "")
}

func textinputStyles(s style.Styles) textinput.Styles {
	st := textinput.StyleState{Text: s.Base, Placeholder: s.Muted, Suggestion: s.Muted, Prompt: s.Focus}
	return textinput.Styles{Focused: st, Blurred: st}
}

func originColor(c *Ctx, i int) string {
	if i < 4 {
		return c.Theme.Origins[i]
	}
	return c.Theme.Tokens.BorderStrong
}

// originCells is a stacked bar of counts by origin, w cells, drawn in to grow.
func originCells(c *Ctx, b [5]int64, w int, grow float64) string {
	var total int64
	for _, v := range b {
		total += v
	}
	if total == 0 || w <= 0 {
		return c.S.Muted.Render("no files")
	}
	cells := make([]int, 5)
	used := 0
	for i, v := range b {
		if v > 0 {
			cells[i] = max(1, int(float64(v)/float64(total)*float64(w)+0.5))
			used += cells[i]
		}
	}
	for used != w {
		big := 0
		for i := range cells {
			if cells[i] > cells[big] {
				big = i
			}
		}
		if used > w {
			cells[big]--
			used--
		} else {
			cells[big]++
			used++
		}
	}
	drawn := int(float64(w)*grow + 0.5)
	var out strings.Builder
	x := 0
	for i, n := range cells {
		for j := 0; j < n; j++ {
			if x < drawn {
				out.WriteString(ink(c, originColor(c, i)).Render("█"))
			} else {
				out.WriteString(c.S.Base.Render(" "))
			}
			x++
		}
	}
	return out.String()
}

// wrapParts lays styled parts on lines of at most w cells, three spaces apart.
// wrapParts flows chips onto lines, breaking only between chips: Lip Gloss and x/ansi wrapping also break at
// hyphens, which would split pack names like wifi-broadcom-modern.
func wrapParts(c *Ctx, parts []string, w int) []string {
	var lines []string
	line := ""
	for _, e := range parts {
		if line != "" && ansi.StringWidth(line)+3+ansi.StringWidth(e) > w {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += c.S.Base.Render("   ")
		}
		line += e
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// firstSentence keeps a description to its first sentence or clause: the detail stays short.
func firstSentence(t string) string {
	for _, sep := range []string{". ", ": "} {
		if i := strings.Index(t, sep); i > 0 && i < 140 {
			return strings.TrimSuffix(t[:i], ".") + "."
		}
	}
	return t
}

// tildePath shortens the home folder to ~.
func tildePath(p string) string { return engine.Tilde(p) }
