package app

import (
	"fmt"
	"io"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// command is one entry of the palette (ctrl+k) and the theme picker (ctrl+t): a Bubbles list item.
type command struct {
	title, group, keys string
	run                func() tea.Cmd
	theme              *theme.Theme // the picker's rows: the swatch and the preview
}

func (c command) FilterValue() string { return c.title + " " + c.group }

// rowDelegate draws a list row on one line: the focus marker, the title with filter matches lit, and the group
// and key at the right. The library keeps the cursor, paging and the fuzzy filter.
type rowDelegate struct{ c *Ctx }

func (d rowDelegate) Height() int                         { return 1 }
func (d rowDelegate) Spacing() int                        { return 0 }
func (d rowDelegate) Update(tea.Msg, *list.Model) tea.Cmd { return nil }
func (d rowDelegate) Render(w io.Writer, m list.Model, i int, it list.Item) {
	c, s := d.c, d.c.S.OnOverlay()
	cmd := it.(command)
	sel := i == m.Index()
	text, mark := s.Base, s.Base.Render(" ")
	if sel {
		text, mark = s.Selected, s.Focus.Render(s.Glyphs.Focus)
	}
	sw := ""
	if cmd.theme != nil { // the picker: four origin swatches, each styled on its own ground
		for _, o := range cmd.theme.Origins {
			sw += ink(c, o).Background(text.GetBackground()).Render("■")
		}
		sw += text.Render("  ")
	}
	title := text.Render(cmd.title)
	if idx := m.MatchesForItem(i); len(idx) > 0 {
		title = lipgloss.StyleRunes(cmd.title, idx, text.Foreground(s.Key.GetForeground()).Bold(true), text)
	}
	title = sw + title
	right := cmd.keys
	if right == "" {
		right = cmd.group
	}
	width := m.Width()
	gap := width - 2 - ansi.StringWidth(title) - ansi.StringWidth(right)
	fill := text.Render(strings.Repeat(" ", max(1, gap)))
	fmt.Fprint(w, mark+text.Render(" ")+title+fill+s.Muted.Inherit(text).Render(right))
}

func newCommandList(c *Ctx, items []list.Item) list.Model {
	l := list.New(items, rowDelegate{c}, 60, 14)
	l.SetShowTitle(false)
	l.SetShowHelp(false)
	l.SetShowStatusBar(false)
	l.SetShowPagination(false)
	l.DisableQuitKeybindings()
	styleList(c, &l)
	return l
}

// styleList puts the filter prompt and the empty note in the theme's overlay roles.
func styleList(c *Ctx, l *list.Model) {
	s := c.S.OnOverlay()
	st := list.DefaultStyles(true)
	st.Filter = textinputStyles(s)
	st.NoItems = s.Muted
	st.DefaultFilterCharacterMatch = s.Key
	l.Styles = st
	l.FilterInput.Prompt = "› "
	l.FilterInput.Placeholder = "type to filter"
}

// commands is every palette entry: screens, look, help and each theme.
func (m *Model) commands() []list.Item {
	var out []list.Item
	for i, s := range m.screens {
		out = append(out, command{title: "Open " + s.Title(), group: "Screens", keys: fmt.Sprint((i + 1) % 10), run: func() tea.Cmd { return Go(i) }})
	}
	msg := func(v tea.Msg) func() tea.Cmd { return func() tea.Cmd { return func() tea.Msg { return v } } }
	out = append(out,
		command{title: "Choose a theme", group: "Look", keys: "ctrl+t", run: msg(openPickerMsg{})},
		command{title: "Next theme", group: "Look", keys: "ctrl+]", run: func() tea.Cmd { return m.cycleTheme(+1) }},
		command{title: "Turn motion on or off", group: "Look", run: msg(motionMsg{})},
		command{title: "Show the keys", group: "Help", keys: "?", run: msg(helpMsg{})},
		command{title: "Quit hao", group: "Help", keys: "ctrl+c", run: msg(QuitMsg{})},
	)
	out = append(out, m.o.Commands...)
	for _, th := range theme.All() {
		out = append(out, command{title: "Theme: " + th.Name, group: "Themes", run: msg(ThemeMsg{ID: th.ID, Save: true})})
	}
	return out
}

// openPalette shows every command with the filter already taking keys.
func (m *Model) openPalette() tea.Cmd {
	l := newCommandList(m.c, m.commands())
	m.pal = &l
	m.pal.SetFilterState(list.Filtering)
	m.pal.FilterInput.SetVirtualCursor(false) // the terminal's own cursor blinks in the filter
	return m.pal.FilterInput.Focus()
}

// paletteKey: enter runs the highlighted command (while filtering too), esc closes, the rest is the list's.
func (m *Model) paletteKey(k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		m.pal = nil
		return nil
	case "enter":
		it, ok := m.pal.SelectedItem().(command)
		m.pal = nil
		if ok && it.run != nil {
			return tea.Batch(it.run(), m.wake())
		}
		return nil
	case "up", "down", "ctrl+p", "ctrl+n": // move while the filter keeps the keys
		if k.String() == "up" || k.String() == "ctrl+p" {
			m.pal.CursorUp()
		} else {
			m.pal.CursorDown()
		}
		return nil
	}
	return filterKey(m.pal, k)
}

// filterKey gives a key to a list that is filtering; a changed filter puts the cursor back on the first match.
func filterKey(l *list.Model, k tea.KeyPressMsg) tea.Cmd {
	before := l.FilterValue()
	next, cmd := l.Update(k)
	*l = next
	if l.FilterValue() != before {
		l.ResetSelected()
	}
	return cmd
}

// openPicker lists the themes; moving previews one on the whole app, enter keeps it, esc puts the old one back.
func (m *Model) openPicker() tea.Cmd {
	var items []list.Item
	for _, th := range theme.All() {
		tag := ""
		switch th.Kind {
		case theme.Brand:
			tag = "brand"
		case theme.Community:
			tag = "community"
		}
		items = append(items, command{title: th.Name, group: tag, theme: &th})
	}
	l := newCommandList(m.c, items)
	l.SetFilteringEnabled(false)
	l.Select(theme.Index(m.c.Theme.ID))
	m.picker = &picker{list: l, was: m.c.Theme.ID}
	return nil
}

type picker struct {
	list list.Model
	was  string
}

func (m *Model) pickerKey(k tea.KeyPressMsg) tea.Cmd {
	p := m.picker
	cur := p.list.SelectedItem().(command)
	switch k.String() {
	case "enter", "space":
		m.picker = nil
		return tea.Batch(func() tea.Msg { return ThemeMsg{ID: cur.theme.ID, Save: true} }, Toast("ok", "theme: "+cur.theme.Name+", kept for next time"))
	case "esc", "q", "ctrl+t":
		m.picker = nil
		was := p.was
		return func() tea.Msg { return ThemeMsg{ID: was} }
	case "tab":
		p.list.CursorDown()
	case "shift+tab":
		p.list.CursorUp()
	default:
		p.list, _ = p.list.Update(k)
	}
	id := p.list.SelectedItem().(command).theme.ID
	return func() tea.Msg { return ThemeMsg{ID: id} }
}

func (m *Model) overlayPalette(base string) string {
	w := min(72, m.w-8)
	m.pal.SetSize(w-6, min(16, m.h-10))
	body := GroundLines(m.c, m.pal.View(), w-6, m.pal.Height()+1, m.c.Theme.Tokens.Overlay)
	box := Dialog(m.c, "Commands", body, w, "")
	m.palX, m.palY = max(1, (m.w-lipgloss.Width(box))/2), max(1, (m.h-lipgloss.Height(box))/2)
	return Compose(m.c, base, box, m.w, m.h)
}

// paletteCursor is the filter's real cursor on the screen: the box's edge and padding, the title and its gap, the
// list's own indent.
func (m *Model) paletteCursor() *tea.Cursor {
	cur := m.pal.FilterInput.Cursor()
	if cur != nil {
		cur.X += m.palX + 1 + 2 + m.pal.Styles.TitleBar.GetPaddingLeft()
		cur.Y += m.palY + 1 + 1 + 2
	}
	return cur
}

func (m *Model) overlayPicker(base string) string {
	p := m.picker
	p.list.SetSize(40, min(len(theme.All()), max(4, m.h-14)))
	lines := GroundLines(m.c, p.list.View(), 40, p.list.Height(), m.c.Theme.Tokens.Overlay)
	cur := p.list.SelectedItem().(command).theme
	s := m.c.S.OnOverlay()
	lines = append(lines, "")
	lines = append(lines, wrap(cur.Blurb, 40, s.Muted)...)
	if cur.Credit != "" {
		lines = append(lines, wrap(cur.Credit, 40, s.Muted)...)
	}
	box := Dialog(m.c, "Theme", lines, 48, "")
	// The picker stands at the right, so the app beside it shows the theme being previewed.
	m.pickX, m.pickY = max(1, m.w-lipgloss.Width(box)-3), 3
	return ComposeAt(m.c, base, box, m.w, m.h, m.pickX, m.pickY)
}

// rowHits are a list's visible rows as click targets "row.N" (N the item's index), its first row at x, y.
func (m *Model) rowHits(l *list.Model, x, y int) []*lipgloss.Layer {
	var out []*lipgloss.Layer
	per := l.Paginator.PerPage
	first := l.Paginator.Page * per
	for i := 0; i < per && first+i < len(l.VisibleItems()); i++ {
		out = append(out, hitbox(fmt.Sprintf("row.%d", first+i), x, y+i, l.Width(), 1).Z(3))
	}
	return out
}

// bindings turns hints into Bubbles key bindings, most important first: the help component drops from the right.
func bindings(hints []style.Hint) []key.Binding {
	sorted := append([]style.Hint(nil), hints...)
	for i := 1; i < len(sorted); i++ { // stable by weight
		for j := i; j > 0 && sorted[j].Weight < sorted[j-1].Weight; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	out := make([]key.Binding, 0, len(sorted))
	for _, h := range sorted {
		out = append(out, key.NewBinding(key.WithKeys(h.Keys), key.WithHelp(h.Keys, h.Action)))
	}
	return out
}

// helpModel is the Bubbles help component in the theme's roles, on ground g.
func helpModel(c *Ctx, s style.Styles, w int) help.Model {
	h := help.New()
	h.SetWidth(w)
	h.ShortSeparator = " " + s.Glyphs.Separator + " "
	h.Ellipsis = s.Glyphs.Ellipsis
	h.Styles = help.Styles{
		ShortKey: s.Key, ShortDesc: s.Hint, ShortSeparator: s.Separator, Ellipsis: s.Muted,
		FullKey: s.Key, FullDesc: s.Base, FullSeparator: s.Separator,
	}
	return h
}

// appKeys follow a screen's own keys in the footer.
var appKeys = []key.Binding{
	key.NewBinding(key.WithKeys("ctrl+k"), key.WithHelp("ctrl+k", "commands")),
	key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
}

// globalKeys are the app's own keys, for the full help.
var globalKeys = []key.Binding{
	key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑ ↓  j k", "move")),
	key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open, choose")),
	key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back; at a screen's start, the sidebar")),
	key.NewBinding(key.WithKeys("1"), key.WithHelp("1 … 0", "jump to a screen")),
	key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit (a build stops safely first)")),
	key.NewBinding(key.WithKeys("ctrl+k"), key.WithHelp("ctrl+k", "every command, by name")),
	key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "choose a theme")),
	key.NewBinding(key.WithKeys("ctrl+]"), key.WithHelp("ctrl+] \\", "next, previous theme")),
	key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "this list")),
	key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "stop now")),
}

func (m *Model) overlayHelp(base string) string {
	s := m.c.S.OnOverlay()
	w := min(96, m.w-8)
	groups := [][]key.Binding{globalKeys}
	title := "Keys"
	scr := m.screens[m.active]
	if km, ok := scr.(interface{ Keys() help.KeyMap }); ok { // a screen with a key map lists its own groups
		groups = append(km.Keys().FullHelp(), globalKeys)
		title = "Keys · " + scr.Title()
	} else if b := bindings(scr.Hints(m.c)); len(b) > 0 {
		groups = [][]key.Binding{b, globalKeys}
		title = "Keys · " + scr.Title()
	}
	h := helpModel(m.c, s, w-6)
	h.FullSeparator = "   "
	view := h.FullHelpView(groups)
	lines := GroundLines(m.c, view, w-6, lipgloss.Height(view), m.c.Theme.Tokens.Overlay)
	lines = append(lines, "", s.Muted.Render("The mouse works too: click the sidebar, rows and panels; scroll logs and pages."))
	return Compose(m.c, base, Dialog(m.c, title, lines, w, ""), m.w, m.h)
}
