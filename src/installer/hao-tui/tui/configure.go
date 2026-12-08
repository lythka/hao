package tui

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// configurePage is what hao is set up for and how it looks: at the left the settings, at the right what the chosen one is.
type configurePage struct {
	rows    picker
	kept    []Place
	err     error
	loading bool
	reads   int
}

type keptMsg struct {
	n    int
	kept []Place
	err  error
}

func (p *configurePage) init() { p.rows = newPicker(nil) }

// refresh says again what each setting is.
func (p *configurePage) refresh(m *UI) {
	mac := "none"
	if c, ok := m.forMac(); ok {
		mac = c.Model
	}
	kept := ""
	for _, k := range p.kept {
		if k.What == "Downloads" {
			kept = k.Path
		}
	}
	p.rows.set([]choice{{id: "mac", name: "Mac", value: mac, about: "the Mac that runs macOS 27; every page starts with it"},
		{id: "kept", name: "Files", value: kept, quiet: true, about: "where the downloads and the images are kept"},
		{id: "theme", name: "Theme", value: m.look.theme.Name, about: "the colours of hao; dark, every one of them"},
		{id: "motion", name: "Motion", value: onOff(m.look.motion), about: "the splash, the menu's marker, layers that fill"},
		{id: "mouse", name: "Mouse", value: onOff(m.mouse), about: "a click does what the arrows and enter do"}})
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (p *configurePage) read(m *UI) tea.Cmd {
	p.loading = true
	p.reads++
	n, ctx, t := p.reads, m.ctx, m.o.Tools
	return func() tea.Msg {
		k, err := t.Kept(ctx)
		return keptMsg{n: n, kept: k, err: err}
	}
}

func (p *configurePage) result(m *UI, msg keptMsg) {
	if msg.n == p.reads {
		p.loading, p.kept, p.err = false, msg.kept, msg.err
		p.refresh(m)
	}
}

// verb is what enter does to the chosen setting, or "".
func (p *configurePage) verb(m *UI) string {
	switch p.rows.id() {
	case "mac":
		return "choose another"
	case "theme":
		return "choose a theme"
	case "motion", "mouse":
		on := m.look.motion
		if p.rows.id() == "mouse" {
			on = m.mouse
		}
		if on {
			return "turn it off"
		}
		return "turn it on"
	}
	return ""
}

func (p *configurePage) keys(m *UI) []key.Binding {
	out := []key.Binding{dialog.Key("↑↓", "move", "up", "down")}
	if v := p.verb(m); v != "" {
		out = append(out, dialog.Key("enter", v))
	}
	return out
}

func (p *configurePage) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "up", "k":
		p.rows.move(-1)
	case "down", "j":
		p.rows.move(1)
	case "enter":
		return p.act(m)
	}
	return nil
}

// act is enter on the chosen setting.
func (p *configurePage) act(m *UI) tea.Cmd {
	switch p.rows.id() {
	case "mac":
		var items []dialog.Item
		at := ""
		for i, c := range m.make.macs {
			name, id, _ := strings.Cut(c.Label, " · ")
			items = append(items, dialog.Item{ID: strconv.Itoa(i), Title: name, Hint: id})
			if i == m.make.mac {
				at = strconv.Itoa(i)
			}
		}
		m.dialog.Push(dialog.NewList("mac", "The Mac hao is set up for", "choose it", items, at, false))
	case "theme":
		var items []dialog.Item
		for _, th := range theme.All() {
			items = append(items, dialog.Item{ID: th.ID, Title: th.Name, Swatch: th.Origins[:]})
		}
		m.dialog.Push(dialog.NewList("theme", "Theme", "use it", items, m.look.theme.ID, false))
	case "motion":
		m.look.motion = !m.look.motion
		m.setSpinner()
		return m.save()
	case "mouse":
		m.mouse = !m.mouse
		return m.save()
	}
	return nil
}

func (p *configurePage) view(m *UI, h int) []string {
	out, _ := p.draw(m, h)
	return out
}

// draw is the page in H rows, and where its rows can be clicked: the facts, the work band (the settings and what the
// chosen one is; at the right what the Mac gets), the next band.
func (p *configurePage) draw(m *UI, h int) ([]string, []hit) {
	s, l := m.look.s, m.lay
	facts, nx := factsBand(s, l, p.tiles(m)), p.next(m)
	bare := 4 + len(p.rows.rows) // the panel's edges, its title, a blank row and every setting
	full := bare + 1 + len(p.about(m, l.w-4))
	_, f, wk, n := bandRows(h, false, len(facts) > 0, nx.there(), workLeast(l, h, nx.there(), bare, full))
	if f == 0 {
		facts = nil
	}
	stride := 0
	left := func(w, h int) []string {
		var rows []string
		rows, stride = p.rows.fitted(s.OnSurface(), w-4, h, !m.inMenu, p.about(m, w-4))
		return s.Panel("Settings", "", append([]string{""}, rows...), w, h)
	}
	work := panes(l, wk, bare, full, left, func(w, h int) []string { return p.gets(m, w, h) })
	var nb []string
	if n > 0 {
		nb = nx.band(s, l.w)
	}
	y := 0
	if facts != nil {
		y = f + 1
	}
	return column(h, facts, work, nb), pickerHits(&p.rows, 0, y+3, l.left, stride)
}

// tiles are what Configure sets, as facts: the Mac, where the files are, the theme.
func (p *configurePage) tiles(m *UI) []tile {
	on := surface(&m.look).s
	mac := tile{"Mac", "none yet", "Make installer asks for one", ""}
	if c, ok := m.forMac(); ok {
		mac = tile{"Mac", c.Model, macNote(c), on.Mark(engine.OK)}
		if c.Kind == "other" {
			mac.mark = on.Mark(engine.Warn)
		}
	}
	files := tile{"Files", "looking", "", ""}
	for _, k := range p.kept {
		if k.What == "Downloads" {
			files = tile{"Files", k.Path, engine.HumanSize(k.Free) + " free", ""}
			if _, w := m.lay.span(0, grid/3); ansi.StringWidth(k.Path) > w-4 { // a path is never cut: it is whole under Files
				files = tile{"Files", engine.HumanSize(k.Free) + " free", "", ""}
			}
		}
	}
	th := m.look.theme
	return []tile{mac, files, {"Theme", th.Name, kindWords[th.Kind], ""}}
}

var kindWords = map[theme.Kind]string{theme.Brand: "hao's own", theme.Original: "made for hao", theme.Community: "a community palette"}

// next is enter on the chosen setting, and what follows it.
func (p *configurePage) next(m *UI) next {
	switch v := p.verb(m); p.rows.id() {
	case "mac":
		return next{does: "choose another Mac", then: "Make installer, Images and NetBoot start with it"}
	case "theme":
		return next{does: "choose a theme", then: "each shows on the screen at once"}
	case "motion":
		return next{does: v, then: "values change at once without it"}
	case "mouse":
		return next{does: v, then: "without it the mouse selects text, to copy it"}
	}
	return next{}
}

// about is what the chosen setting is, W wide, under the settings in their panel.
func (p *configurePage) about(m *UI, w int) []string {
	on := surface(&m.look)
	in := min(w, prose)
	switch p.rows.id() {
	case "mac":
		if _, ok := m.forMac(); !ok {
			return words("No Mac is chosen yet. Make installer, Images and NetBoot start with the one chosen here, and each can still choose another.", in, on.s.Base)
		}
		return words("Make installer, Images and NetBoot start with it, and each can still choose another.", in, on.s.Base)
	case "kept":
		return p.places(m, on, w)
	case "theme":
		th := m.look.theme
		lines := words(sentence(th.Blurb)+".", in, on.s.Base)
		if th.Credit != "" {
			lines = append(lines, words(th.Credit, in, on.s.Muted)...)
		}
		return append(append(lines, ""), colours(on, th, in)...)
	case "motion":
		return words("Off: every value changes at once, there is no splash, and the time still counts.", in, on.s.Base)
	}
	return words("Off: the mouse selects text in the terminal, to copy it.", in, on.s.Base)
}

// gets is the work band's right panel, W by H: the image for the Mac hao is set up for, as Make installer draws it. With
// no Mac chosen yet it is the image for the first Mac of the list, which Make installer starts with; the stack's heading
// names the model.
func (p *configurePage) gets(m *UI, w, h int) []string {
	return imagePanel(m, m.shownMac(), nil, w, h)
}

// shownMac is the Mac whose image the pages beside the installer draw when none of their own is chosen: the one hao is
// set up for, or the first of the list, which Make installer starts with.
func (m *UI) shownMac() engine.Choice {
	c, ok := m.forMac()
	if !ok && len(m.make.macs) > 0 {
		c = m.make.macs[0]
	}
	return c
}

// stripH is the stack's panel where the page has one column: its heading and the layers side by side in one row.
const stripH = 5

// rowsH is the fewest rows of the stack's panel that show a row for each layer of an image of nine.
const rowsH = 13

// workLeast is the fewest rows the work band of a page H rows high asks for (NEXT: it has a next band). In one column
// that is the left panel and the stack's strip under it where under would show both, so that the facts go before the
// stack does; where it would not, the facts stay while the left panel has its FULL rows.
func workLeast(l layout, h int, next bool, bare, full int) int {
	if next {
		h -= nextH + 1
	}
	switch {
	case l.right > 0:
	case h >= full+1+stripH:
		return full + 1 + stripH
	case h < full && h >= bare+1+stripH:
		return bare + 1 + stripH
	case h >= full: // what is said about the chosen row, before the facts
		return max(10, full)
	}
	return max(10, bare)
}

// under is the rows the stack's panel has under the left panel on the pages beside the installer, where the page has one
// column H rows high; 0: it is left out and the left panel has every row. The left panel needs BARE rows for its list,
// FULL for the list with what it says about the chosen row, and is NATURAL rows as tall as its content. The stack is there
// when the left panel has FULL rows over it, or when not even alone it has them; it is a row a layer where there is room
// for that, else its strip.
func under(h, bare, full, natural int) int {
	if rest := h - natural - 1; rest >= stripH {
		if rest > stripH {
			return rest
		}
		return 0
	}
	need := full
	if h < full {
		need = bare
	}
	switch {
	case h-need-1 < stripH:
		return 0
	case h-need-1 >= rowsH:
		return rowsH
	}
	return stripH
}

// panes is the work band of the pages beside the installer in H rows: LEFT, which records its own places, and the stack
// (workBand; under).
func panes(l layout, h, bare, full int, left, right func(w, h int) []string) []string {
	stack := 0
	if l.right == 0 {
		stack = under(h, bare, full, len(left(l.w, 0)))
	}
	rows, _ := workBand(l, h, stack,
		func(w, h int) ([]string, []place) { return left(w, h), nil },
		func(w, h int) ([]string, []place) { return right(w, h), nil })
	return rows
}

// imagePanel is the work band's right panel on the pages beside the installer: the image for Mac C as the stack's
// component draws it before a job, by size where it was measured, W by H. Nothing in it can be chosen. A Mac whose image
// has no layers to draw gets the list of its parts, as the first question shows it. FOOT is under the stack where the
// panel has room for both.
func imagePanel(m *UI, c engine.Choice, foot []string, w, h int) []string {
	im := m.o.Installer.Image(c.Model) // no IO
	sc := scene{im: &im, ks: bricks(&im, nil), v: byOrder, at: -1, picture: true, spin: m.spin.View(), now: m.clock}
	if im.sized() {
		sc.v = bySize
	} else {
		name, line := im.mac()
		sc.plate = plate{name: name, rest: line}
	}
	var st stack // at rest: every size at its value
	if h-2-len(foot) < rowsH-2 {
		foot = nil
	}
	rows, _ := st.render(surface(&m.look), sc, w-4, h-2-len(foot))
	if sc.v == bySize && len(rows) <= 4 { // no room to scale: a row a layer where there is room for that
		order := sc
		order.v = byOrder
		if more, _ := st.render(surface(&m.look), order, w-4, h-2-len(foot)); len(more) > 4 {
			sc, rows = order, more
		}
	}
	if len(rows) > 0 {
		out, _ := stackPanel(&m.look, &st, sc, foot, w, h)
		return out
	}
	on := surface(&m.look)
	lines := para(macNote(c)+". hao knows no layers for this Mac by its name; the installer finds what it can.", w-4, on.s.Base)
	if parts := m.o.Installer.Drivers(c.Model); len(parts) > 0 {
		lines = covered(on, parts, w-4)
	}
	title := "The image"
	if c.Model != "" {
		title = "The image for " + c.Model
	}
	return m.look.s.Panel(title, "", append([]string{""}, lines...), w, h)
}

// places are where the downloads and the images are: a tile for each, its path bright, how much is there and the room
// left under it.
func (p *configurePage) places(m *UI, on *look, w int) []string {
	switch {
	case p.loading && len(p.kept) == 0:
		return []string{m.spin.View() + on.s.Base.Render(" Looking")}
	case p.err != nil:
		return append([]string{on.s.Error.Render(on.s.Glyphs.Cross + " Could not be read")}, words(sentence(stopOf(p.err).Why)+".", w, on.s.Base)...)
	}
	var tiles []tile
	for _, k := range p.kept {
		var size []string
		if k.Bytes > 0 {
			size = append(size, engine.HumanSize(k.Bytes)+" here")
		}
		if k.Free > 0 {
			size = append(size, engine.HumanSize(k.Free)+" free")
		}
		tiles = append(tiles, tile{k.What, k.Path, strings.Join(size, ", "), ""})
	}
	// tiles on the panel: a step lighter than it, as a panel is on the canvas
	out := tileRows(m.look.s.Raised(), tiles, w, 24)
	if out == nil {
		for _, t := range tiles {
			out = append(out, on.s.Muted.Render(t.label))
			for _, line := range pathLines(t.value, w) {
				out = append(out, on.s.Title.Render(line))
			}
			out = append(out, on.s.Base.Render(t.status), "")
		}
	}
	return out
}

// colours are the theme's colours side by side, each with its name: the four sources, the three states, the three inks.
// Colour is never the only sign: each is named, and a state has its mark.
func colours(l *look, th theme.Theme, w int) []string {
	s := l.s
	sw := func(c string) string { return ink(l, c).Render(s.Glyphs.Swatch) }
	var src []string
	for i, n := range engine.OriginNames[:4] {
		src = append(src, sw(th.Origins[i])+" "+s.Base.Render(sentence(n)))
	}
	k := th.Tokens
	states := []string{s.Success.Render(s.Glyphs.Check + " done"), s.Warning.Render(s.Glyphs.Warn + " warning"), s.Error.Render(s.Glyphs.Cross + " failed")}
	inks := []string{s.Title.Render("bright"), s.Base.Render("normal"), s.Muted.Render("quiet"), ink(l, k.Accent).Bold(true).Render("main action")}
	row := func(items []string) []string {
		return []string{lipgloss.JoinHorizontal(lipgloss.Top, strings.Join(items, "   "))}
	}
	var out []string
	for _, r := range [][]string{src, states, inks} {
		line := row(r)[0]
		if lipgloss.Width(line) > w { // two to a row
			for i := 0; i < len(r); i += 2 {
				out = append(out, row(r[i:min(i+2, len(r))])...)
			}
			continue
		}
		out = append(out, line)
	}
	return out
}
