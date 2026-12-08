package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// The last row is the same six keys and ? on every screen, each in a slot of its own, in this order. A slot keeps its place
// when its key does nothing here: it is left empty, and nothing after it moves. A key that is not one of them (r, n, l,
// 1 to 5) is in ? only.
var slots = []struct {
	keys   []string // the hints that go in it, by the name they show
	widest string   // the longest words it holds
}{
	{[]string{"↑↓"}, "scroll"},
	{[]string{"←→", "tab"}, "other pane"},         // the arrows take it where they do more than tab: the steps of the stack's explanation
	{[]string{"enter"}, "put on an installer xx"}, // what enter does is said in at most 22 cells
	{[]string{"space"}, "try again"},
	{[]string{"esc"}, "follow"},
	{[]string{"v"}, "how it is built"}, // the stack's views: by size, by order, how the image is built
	{[]string{"?"}, "keys"},
}

// enterWords is the room of enter's words. A longer one moves the slots after it.
const enterWords = 22

// footing is how the slots are set in a width: which of them show their words, and the gap between them.
type footing struct {
	words [7]bool
	gap   int
}

// footings are tried in turn, the richest first.
var footings = []footing{
	{[7]bool{true, true, true, true, true, true, true}, 3},
	{[7]bool{true, true, true, true, true, true, true}, 2},
	{[7]bool{false, false, true, true, true, true, true}, 2},
	{[7]bool{false, false, true, true, true, false, true}, 2},
	{[7]bool{false, false, true, true, true, false, false}, 1},
}

// slotted are the hints in their slots: nil where a slot is empty. Where two hints may take a slot, the first of its keys
// wins.
func slotted(keys []key.Binding) (in [7]*key.Binding) {
	for n, sl := range slots {
		for _, name := range sl.keys {
			for i := range keys {
				if keys[i].Help().Key == name && in[n] == nil {
					in[n] = &keys[i]
				}
			}
		}
	}
	return in
}

// slotWidths are the slots' widths in a footing.
func slotWidths(s style.Styles, f footing, in [7]*key.Binding) [7]int {
	var out [7]int
	for i, sl := range slots {
		name := sl.keys[0]
		if in[i] != nil {
			name = in[i].Help().Key
		}
		out[i] = ansi.StringWidth(name)
		if f.words[i] {
			words := ansi.StringWidth(sl.widest)
			if in[i] != nil {
				words = max(words, ansi.StringWidth(in[i].Help().Desc))
			}
			out[i] += 1 + words
		}
	}
	return out
}

// footingFor is the richest footing that fits W cells.
func footingFor(s style.Styles, in [7]*key.Binding, w int) (footing, [7]int) {
	for _, f := range footings {
		ws, total := slotWidths(s, f, in), f.gap*(len(slots)-1)
		for _, x := range ws {
			total += x
		}
		if total <= w {
			return f, ws
		}
	}
	f := footings[len(footings)-1]
	return f, slotWidths(s, f, in)
}

// footRow is the last row, W cells wide.
func footRow(s style.Styles, keys []key.Binding, w int) string {
	in := slotted(keys)
	f, ws := footingFor(s, in, w)
	var b strings.Builder
	for i := range slots {
		if i > 0 {
			b.WriteString(strings.Repeat(" ", f.gap))
		}
		text := ""
		if k := in[i]; k != nil {
			text = s.Key.Render(k.Help().Key)
			if f.words[i] && k.Help().Desc != "" {
				text += s.Hint.Render(" " + k.Help().Desc)
			}
		}
		b.WriteString(text + strings.Repeat(" ", max(0, ws[i]-ansi.StringWidth(text))))
	}
	return ansi.Truncate(strings.TrimRight(b.String(), " "), w, "")
}

// footAt is the hint under column X of the last row.
func footAt(s style.Styles, keys []key.Binding, w, x int) (key.Binding, bool) {
	in := slotted(keys)
	f, ws := footingFor(s, in, w)
	from := 0
	for i := range slots {
		if x >= from && x < from+ws[i] && in[i] != nil {
			return *in[i], true
		}
		from += ws[i] + f.gap
	}
	return key.Binding{}, false
}

// footKeys are the hints of the last row: what the six keys and ? do here and now.
func (m *UI) footKeys() []key.Binding {
	keys := m.pageKeys()
	if m.inMenu {
		keys = []key.Binding{dialog.Key("↑↓", "open a page", "up", "down"), dialog.Key("enter", "go to the page")}
	}
	keys = append(keys, dialog.Key("tab", m.tabWords()), dialog.Key("?", "keys"))
	return keys
}

// tabWords say where tab goes from here.
func (m *UI) tabWords() string {
	switch {
	case m.inMenu:
		return "page"
	case m.nextPane():
		return "other pane"
	}
	return "menu"
}

// pageKeys are the keys that do something on this page now, the six first.
func (m *UI) pageKeys() []key.Binding {
	if r := m.run; r != nil && r.page == m.page {
		return r.keys()
	}
	switch m.page {
	case pageMake:
		return m.make.keys()
	case pageImages:
		return m.images.keys()
	case pageNetBoot:
		return m.netboot.keys(m)
	case pageConfigure:
		return m.configure.keys(m)
	}
	return m.updates.keys(m)
}

func (r *run) keys() []key.Binding {
	if r.showLog {
		return []key.Binding{dialog.Key("↑↓", "scroll", "up", "down"), dialog.Key("esc", "close"), dialog.Key("end", "newest")}
	}
	log := dialog.Key("l", "the log")
	switch {
	case !r.done:
		out, get := []key.Binding{dialog.Key("↑↓", "move", "up", "down")}, files(&r.board)
		if !r.inStack(get) {
			if v := get[r.file(get)].verb(); v != "" {
				out = append(out, dialog.Key("space", v))
			}
		}
		if r.at.moved {
			out = append(out, dialog.Key("esc", "follow"))
		}
		return append(out, log)
	case r.installer() && r.err != nil:
		return []key.Binding{dialog.Key("enter", "try again"), dialog.Key("esc", "back"), dialog.Key("c", "copy what went wrong"), log}
	case r.installer():
		return []key.Binding{dialog.Key("enter", "make another"), dialog.Key("esc", "back"), log}
	}
	return []key.Binding{dialog.Key("enter", "back"), dialog.Key("esc", "back"), log}
}

// fullKeys are every key, for ?: this page's, then those that are the same everywhere.
func (m *UI) fullKeys() [][]key.Binding {
	here := m.pageKeys()
	if m.inMenu {
		here = m.footKeys()[:2]
	}
	everywhere := []key.Binding{dialog.Key("tab", "the other pane, or the menu"), dialog.Key("1-5", "open a page", "1", "2", "3", "4", "5"),
		dialog.Key("ctrl+k", "find a setting or a page")}
	if m.run != nil {
		everywhere = append(everywhere, dialog.Key("l", "the log of the job"))
	}
	quit := dialog.Key("q", "quit")
	if m.run.running() {
		quit = dialog.Key("q", "stop the job, or stop and quit")
	}
	return [][]key.Binding{here, append(everywhere, quit, dialog.Key("ctrl+c", "stop and quit"))}
}

// finds are what ctrl+k finds: every row of every pane, by its name, and where it is.
func (m *UI) finds() []dialog.Item {
	var out []dialog.Item
	for i, n := range pageNames {
		out = append(out, dialog.Item{ID: "page:" + pageIDs[i], Title: n, Hint: "page"})
	}
	for _, r := range m.configure.rows.rows {
		out = append(out, dialog.Item{ID: "configure:" + r.id, Title: r.name, Hint: "Configure"})
	}
	for _, r := range m.updates.rows.rows {
		out = append(out, dialog.Item{ID: "update:" + r.id, Title: r.name, Hint: "Update"})
	}
	return append(out, dialog.Item{ID: "images:new", Title: newImage, Hint: "Images"})
}

// find opens the pane of the row ID with the cursor on it. It does nothing more: what the row does is enter's, there.
func (m *UI) find(id string) tea.Cmd {
	where, row, _ := strings.Cut(id, ":")
	m.toMenu(false)
	switch where {
	case "page":
		for i, p := range pageIDs {
			if p == row {
				return m.open(page(i))
			}
		}
	case "configure":
		m.configure.rows.to(row)
		return m.open(pageConfigure)
	case "update":
		m.updates.rows.to(row)
		return m.open(pageUpdate)
	case "images":
		m.images.toNew()
		return m.open(pageImages)
	}
	return nil
}
