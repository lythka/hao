package tui

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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
	p.rows.set([]choice{{id: "mac", name: "Mac", value: mac}, {id: "kept", name: "Files", value: kept, quiet: true},
		{id: "theme", name: "Theme", value: m.look.theme.Name}, {id: "motion", name: "Motion", value: onOff(m.look.motion)},
		{id: "mouse", name: "Mouse", value: onOff(m.mouse)}})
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

// draw is the page in H rows, and where its rows can be clicked: the settings and what the chosen one is, two filled
// panels on the page's grid that reach its last row.
func (p *configurePage) draw(m *UI, h int) ([]string, []hit) {
	s := m.look.s
	list := func(w, h int) []string {
		return s.Panel("", "", p.rows.view(s.OnSurface(), w-4, len(p.rows.rows), !m.inMenu), w, h)
	}
	out, _, _ := pair(m.lay, h, list, func(w, h int) []string { return p.about(m, w, h) })
	return out, pickerHits(&p.rows, 0, 1, min(m.lay.w, max(m.lay.left, 1)))
}

// about is what the chosen setting is, W by H.
func (p *configurePage) about(m *UI, w, h int) []string {
	s, on := m.look.s, surface(&m.look)
	in := min(w-4, prose)
	panel := func(title, meta string, lines ...string) []string {
		return s.Panel(title, meta, append([]string{""}, lines...), w, h)
	}
	switch p.rows.id() {
	case "mac":
		c, ok := m.forMac()
		if !ok {
			return panel("No Mac yet", "", words("Choose the Mac that will run macOS 27. Make installer, Images and NetBoot start with it, and each can still choose another.", in, on.s.Base)...)
		}
		name, id, _ := strings.Cut(c.Label, " · ")
		if c.Kind == "other" {
			name, id = "Another Intel Mac", c.Model
		}
		return panel(name, id, macGets(m, on, c, in)...)
	case "kept":
		return panel("Where hao keeps its files", "", p.places(m, on, in)...)
	case "theme":
		th := m.look.theme
		lines := words(sentence(th.Blurb)+".", in, on.s.Base)
		if th.Credit != "" {
			lines = append(lines, words(th.Credit, in, on.s.Muted)...)
		}
		return panel(th.Name, string(th.Kind), append(append(lines, ""), colours(on, th, in)...)...)
	case "motion":
		return panel("Motion", onOff(m.look.motion), words("The splash, the menu's marker, layers that fill and one spinner on running work. Off: every value changes at once, and the time still counts.", in, on.s.Base)...)
	}
	return panel("Mouse", onOff(m.mouse), words("On: a click does what the arrows and enter do. Off: the mouse selects text in the terminal, to copy it.", in, on.s.Base)...)
}

// macGets is what Mac C gets from the release.
//
// The stack's place: this is to be the stack of layers the Make page draws for the chosen Mac, with the same layer and
// source names (the stack's owner provides it at the merge). Until then it is the list the first question shows.
func macGets(m *UI, on *look, c engine.Choice, w int) []string {
	parts := m.o.Installer.Drivers(c.Model)
	if len(parts) == 0 {
		return para(macNote(c)+". hao knows no drivers for this Mac by its name; the installer finds what it can.", w, on.s.Base)
	}
	return append([]string{on.s.Muted.Render("Drivers")}, drivers(on, parts, w)...)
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
			out = append(out, on.s.Muted.Render(t.label), on.s.Title.Render(t.value), on.s.Base.Render(t.line), "")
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
