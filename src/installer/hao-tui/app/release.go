package app

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"charm.land/bubbles/v2/table"

	"charm.land/bubbles/v2/tree"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Release explores release.json: what the release is, its packs and recipes, every file it downloads with its
// sha256, and its notes. Read-only.
type Release struct {
	tab   int
	tree  tree.Model
	built bool
	dl    table.Model // Downloads: a Bubbles table that keeps its own cursor and scrolling
	dlW   int
	notes viewport.Model
	grow  Spring
}

var releaseTabs = []string{"Overview", "Packs", "Downloads", "Notes"}

func NewRelease() *Release { return &Release{grow: NewSpring(0), notes: viewport.New()} }

func (r *Release) Title() string   { return "Release" }
func (r *Release) Typing() bool    { return false }
func (r *Release) Animating() bool { return r.grow.Pos != r.grow.To }
func (r *Release) AtStart() bool   { return true }
func (r *Release) Restyle(c *Ctx)  { r.built = false }
func (r *Release) Init(c *Ctx) tea.Cmd {
	r.grow.Aim(1, c.Motion)
	return nil
}

// buildTree makes the Packs tree: each pack with its phase, its recipes under it with their digests.
func (r *Release) buildTree(c *Ctx, w, h int) {
	rel := c.Release
	s := c.S
	root := tree.Root("release " + rel.Version)
	names := make([]string, 0, len(rel.Packs))
	for n, p := range rel.Packs {
		if len(p.Recipes) > 0 {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		p := rel.Packs[n]
		node := tree.Root(fmt.Sprintf("%s  (%d, %s)", n, len(p.Recipes), p.Phase))
		for _, rc := range p.Recipes {
			d := string(rel.Recipes[rc])
			if len(d) > 12 {
				d = d[:12]
			}
			label := rc
			if d != "" {
				label += "  " + d
			} else {
				label += "  not in this release's set"
			}
			node.Child(tree.Root(label))
		}
		node.Close()
		root.Child(node)
	}
	m := tree.New(root, w, h)
	st := tree.DefaultDarkStyles()
	st.TreeStyle = s.Base
	st.NodeStyle = s.Base
	st.RootNodeStyle = s.Title
	st.ParentNodeStyle = s.Base.Bold(true)
	st.SelectedNodeStyle = s.Selected
	st.EnumeratorStyle = s.Separator
	st.SelectedEnumeratorStyle = s.Focus
	st.IndenterStyle = s.Separator
	st.CursorStyle = s.Focus
	st.OpenIndicatorStyle = s.Muted
	st.HelpStyle = s.Muted
	m.SetStyles(st)
	m.SetShowHelp(false)
	m.SetCursorCharacter(s.Glyphs.Focus)
	m.SetOpenCharacter(s.Glyphs.Collapse)
	m.SetClosedCharacter(s.Glyphs.Expand)
	r.tree = m
	r.built = true
}

func (r *Release) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case animMsg:
		r.grow.Step(c.Motion)
		return nil
	case tea.MouseWheelMsg:
		if r.tab == 3 {
			var cmd tea.Cmd
			r.notes, cmd = r.notes.Update(msg)
			return cmd
		}
		return nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "right", "l", "]":
			if r.tab == 1 && msg.String() != "]" { // the tree opens and closes packs with ←→
				break
			}
			r.tab = (r.tab + 1) % len(releaseTabs)
			return nil
		case "left", "h", "[":
			if r.tab == 1 && msg.String() != "[" {
				break
			}
			r.tab = (r.tab - 1 + len(releaseTabs)) % len(releaseTabs)
			return nil
		}
		if c.Release == nil {
			return nil
		}
		switch r.tab {
		case 1:
			if r.built {
				var cmd tea.Cmd
				r.tree, cmd = r.tree.Update(msg)
				return cmd
			}
		case 2:
			if len(r.dl.Rows()) == 0 { // keys before the first frame: build the table first
				r.downloads(c, max(r.dlW, 100), 30)
			}
			if msg.String() == "c" && r.dl.Cursor() < len(c.Release.Downloads) {
				d := c.Release.Downloads[r.dl.Cursor()]
				return tea.Batch(tea.SetClipboard(d.SHA256), Toast("ok", "copied the sha256 of "+d.Name))
			}
			var cmd tea.Cmd
			r.dl, cmd = r.dl.Update(msg)
			return cmd
		case 3:
			var cmd tea.Cmd
			r.notes, cmd = r.notes.Update(msg)
			return cmd
		}
	}
	return nil
}

func (r *Release) Hints(c *Ctx) []style.Hint {
	h := []style.Hint{{Keys: "←→", Action: "tabs"}}
	if r.tab == 1 {
		h = []style.Hint{{Keys: "[ ]", Action: "tabs"}}
	}
	switch r.tab {
	case 1:
		h = append(h, style.Hint{Keys: "enter", Action: "open pack", Weight: 1})
	case 2:
		h = append(h, style.Hint{Keys: "↑↓", Action: "file", Weight: 1}, style.Hint{Keys: "c", Action: "copy sha256", Weight: 2})
	case 3:
		h = append(h, style.Hint{Keys: "↑↓", Action: "scroll", Weight: 1})
	}
	return append(h, style.Hint{Keys: "esc", Action: "sidebar", Weight: 4})
}

func (r *Release) View(c *Ctx, w, h int) []string {
	s := c.S
	out := []string{"", r.tabRow(c, w), s.Separator.Render(strings.Repeat(s.Glyphs.Rule, w)), ""}
	if c.Release == nil {
		return append(out, s.Base.Render("No release.json. Pass --release PATH."))
	}
	room := h - len(out)
	switch r.tab {
	case 0:
		out = append(out, r.overview(c, w)...)
	case 1:
		if !r.built || r.tree.Width() != w || r.tree.Height() != room {
			r.buildTree(c, min(w, 80), room)
		}
		out = append(out, strings.Split(r.tree.View(), "\n")...)
	case 2:
		out = append(out, r.downloads(c, w, room)...)
	case 3:
		lines := Markdown(c, notesMarkdown(c), min(w, 80))
		r.notes.SetWidth(w)
		r.notes.SetHeight(room)
		r.notes.SetContent(strings.Join(lines, "\n"))
		out = append(out, strings.Split(r.notes.View(), "\n")...)
	}
	return out
}

func (r *Release) tabRow(c *Ctx, w int) string {
	s := c.S
	out := ""
	for i, t := range releaseTabs {
		if i == r.tab {
			out += s.Focus.Render(s.Glyphs.Focus) + s.Title.Render(t) + s.Base.Render("   ")
		} else {
			out += s.Base.Render(" ") + s.Muted.Render(t) + s.Base.Render("   ")
		}
	}
	return out
}

func (r *Release) overview(c *Ctx, w int) []string {
	rel := c.Release
	short := func(h string) string {
		if len(h) > 12 {
			return h[:12]
		}
		return h
	}
	sig := "signed; hao checks it before it uses the release"
	if !rel.Signed() {
		sig = "not signed"
	}
	facts := [][2]string{
		{"Version", rel.Version + ", " + rel.Channel},
		{"Signature", sig},
		{"macOS", c.Data.MacOSName(rel.GoldenBuild)},
		{"Intel drivers", "macOS Tahoe " + rel.DonorBuild},
		{"OCLP", short(rel.OCLP)},
		{"hao-patcher", short(rel.HaoPatcher)},
		{"hao-runtime", short(rel.HaoRuntime)},
		{"Recipes", fmt.Sprintf("%d in %d packs", len(rel.Recipes), countPacks(rel))},
		{"Made on your Mac", fmt.Sprintf("%d parts, from Apple's files", len(rel.MadeOnMac))},
		{"State", rel.State},
	}
	p := c.On()
	ps := p.S
	var factRows [][]string
	for _, f := range facts {
		factRows = append(factRows, f[:])
	}
	ws := Ratio(w, 2, 45, 55)
	leftW := ws[0] - 4
	if w < 100 {
		leftW = w - 4
	}
	left := Grid(factRows, leftW, ps.Muted.Width(18), ps.Base)
	if w < 100 {
		out := Panel(c, "Release", "", left, w, 0)
		out = append(out, "")
		return append(out, Panel(c, "Downloaded before the build", "", OriginBar(p, engine.OriginBytes(rel), w-4, r.grow.Pos, "", fetchNote(c))[1:], w, 0)...)
	}
	right := OriginBar(p, engine.OriginBytes(rel), ws[1]-4, r.grow.Pos, "", fetchNote(c))[1:]
	if n := len(rel.Unvalidated); n > 0 {
		right = append(right, "", glyph(ps, engine.Warn)+ps.Base.Render(fmt.Sprintf(" %d parts are not yet proven on hardware", n)), ps.Muted.Render("  the Notes tab lists them"))
	}
	hgt := max(len(left), len(right)) + 3
	out := Columns(c, 2, ws, Panel(c, "Release", "", left, ws[0], hgt), Panel(c, "Downloaded before the build", "by source", right, ws[1], hgt))
	// Below: the packs and the largest downloads, drawn to scale.
	var packs []string
	names := make([]string, 0, len(rel.Packs))
	for n, pk := range rel.Packs {
		if len(pk.Recipes) > 0 {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var packRows [][]string
	for _, n := range names {
		pk := rel.Packs[n]
		packRows = append(packRows, []string{n, fmt.Sprint(len(pk.Recipes)), plural(len(pk.Recipes), "recipe", "recipes") + " · " + pk.Phase})
	}
	packs = Grid(packRows, ws[0]-4, ps.Base.Width(22), ps.Title.Width(4).Align(lipgloss.Right).PaddingRight(1), ps.Muted)
	dl := append([]engine.Download{}, rel.Downloads...)
	sort.Slice(dl, func(i, j int) bool { return dl[i].Size > dl[j].Size })
	var big []string
	top := int64(1)
	if len(dl) > 0 {
		top = dl[0].Size
	}
	barW := max(8, ws[1]-4-34)
	for i, d := range dl {
		if i == len(packs) || i == 10 {
			break
		}
		o := engine.OriginOf(d.Row)
		name := ansi.Truncate(d.Name, 22, "…")
		big = append(big, ps.Base.Render(fmt.Sprintf("%-23s", name))+ps.Bar(barW, float64(d.Size)/float64(top), p.Theme.Tokens.Border, p.S.Tokens.BG, originColor(p, o))+ps.Muted.Render(fmt.Sprintf(" %9s", engine.HumanSize(d.Size))))
	}
	h2 := max(len(packs), len(big)) + 3
	out = append(out, "")
	return append(out, Columns(c, 2, ws, Panel(c, "Packs", fmt.Sprintf("%d with recipes", len(names)), packs, ws[0], h2),
		Panel(c, "Largest files", "by size", big, ws[1], h2))...)
}

func (r *Release) downloads(c *Ctx, w, room int) []string {
	s := c.S
	dl := c.Release.Downloads
	if r.dlW != w || len(r.dl.Rows()) != len(dl) { // (re)build on a new width or release
		nameW := min(46, max(16, w-60))
		cols := []table.Column{{Title: "File", Width: nameW}, {Title: "Size", Width: 9}, {Title: "sha256", Width: 13},
			{Title: "Origin", Width: 8}, {Title: "From", Width: max(8, w-nameW-9-13-8-10)}}
		var rows []table.Row
		for _, d := range dl {
			host := ""
			if u, err := url.Parse(d.URL); err == nil {
				host = u.Host
			}
			rows = append(rows, table.Row{d.Name, engine.HumanSize(d.Size), d.SHA256[:min(12, len(d.SHA256))],
				engine.OriginNames[engine.OriginOf(d.Row)], host})
		}
		cur := r.dl.Cursor()
		r.dl = table.New(table.WithColumns(cols), table.WithRows(rows), table.WithFocused(true))
		r.dl.SetCursor(min(cur, max(0, len(rows)-1)))
		r.dlW = w
	}
	r.dl.SetStyles(table.Styles{Header: s.Muted.Bold(true).Padding(0, 1), Cell: s.Base.Padding(0, 1), Selected: s.Selected})
	r.dl.SetWidth(w)
	r.dl.SetHeight(max(3, room-5))
	out := strings.Split(s.Ground(r.dl.View(), w, r.dl.Height(), c.Theme.Tokens.BG), "\n")
	if i := r.dl.Cursor(); i < len(dl) {
		d := dl[i]
		link := lipgloss.NewStyle().Hyperlink(d.URL)
		if !c.NoColor {
			link = link.Foreground(lipgloss.Color(c.Theme.Tokens.Info)).Background(lipgloss.Color(c.S.Tokens.BG))
		}
		out = append(out, "", label(s, "Row", 8)+s.Base.Render(d.Row+" · "+engine.OriginNames[engine.OriginOf(d.Row)]),
			label(s, "sha256", 8)+s.Base.Render(d.SHA256),
			label(s, "From", 8)+link.Render(ansi.Truncate(d.URL, max(10, w-10), "…")))
	}
	return out
}

func notesMarkdown(c *Ctx) string {
	rel := c.Release
	var b strings.Builder
	fmt.Fprintf(&b, "# hao %s\n\n", rel.Version)
	fmt.Fprintf(&b, "macOS 27 **%s** for Intel Macs, with the Intel drivers of macOS Tahoe **%s**, OpenCore Legacy Patcher's hardware support and **%d** hao recipes.\n\n",
		c.Data.MacOSName(rel.GoldenBuild), rel.DonorBuild, len(rel.Recipes))
	if len(rel.ProvenModels) > 0 {
		fmt.Fprintf(&b, "## Proven on\n\n")
		for _, m := range rel.ProvenModels {
			fmt.Fprintf(&b, "- %s (`%s`)\n", c.Data.ModelName(m), m)
		}
		b.WriteString("\n")
	}
	if len(rel.Notes) > 0 {
		b.WriteString("## Notes\n\n")
		for _, n := range rel.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
		b.WriteString("\n")
	}
	if st := strings.Join(strings.Fields(c.Data.Statement), " "); st != "" {
		b.WriteString("## Security\n\n> " + st + "\n\n")
	}
	if len(rel.Unvalidated) > 0 {
		b.WriteString("## Not yet proven on hardware\n\n")
		for _, u := range rel.Unvalidated {
			fmt.Fprintf(&b, "- %s\n", u)
		}
		b.WriteString("\n")
	}
	b.WriteString("## Check it yourself\n\nEvery download is pinned by its sha256 in `release.json`. Run `hao verify-release` to check the signature, the sums and the tag.\n")
	return b.String()
}
