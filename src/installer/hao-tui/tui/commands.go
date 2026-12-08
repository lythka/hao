package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// The last row is the six keys in one order, from the left and two cells apart: move, the other pane, enter, space, esc,
// v. A key that does nothing here is not there, and the ones after it close up; ? is at the right edge. A key that is not
// one of the six (r, n, l, 1 to 5) is in ? only.
var order = [][]string{{"↑↓"}, {"←→", "tab"}, {"enter"}, {"space"}, {"esc"}, {"v"}}

// footGap is between two keys of the last row.
const footGap = 2

// inOrder are the six keys of KEYS that are there, in the last row's order, and ?.
func inOrder(keys []key.Binding) (six []key.Binding, help *key.Binding) {
	for _, names := range order {
	found:
		for _, name := range names {
			for i := range keys {
				if keys[i].Help().Key == name {
					six = append(six, keys[i])
					break found
				}
			}
		}
	}
	for i := range keys {
		if keys[i].Help().Key == "?" {
			help = &keys[i]
		}
	}
	return six, help
}

// footWords is the hints with words where W has room for all of them, from the richest form down: every key with its
// words, then the arrows and tab with their keys alone, then v too.
func footWords(six []key.Binding, help *key.Binding, w int) []bool {
	plain := map[string]bool{}
	for _, drop := range [][]string{nil, {"↑↓", "←→", "tab"}, {"↑↓", "←→", "tab", "v"}, {"↑↓", "←→", "tab", "v", "esc", "space"}} {
		for _, k := range drop {
			plain[k] = true
		}
		words, total := make([]bool, len(six)), 0
		for i, k := range six {
			words[i] = !plain[k.Help().Key] && k.Help().Desc != ""
			total += ansi.StringWidth(k.Help().Key) + footGap
			if words[i] {
				total += 1 + ansi.StringWidth(k.Help().Desc)
			}
		}
		if help != nil {
			total += ansi.StringWidth("? keys") + footGap
		}
		if total <= w {
			return words
		}
	}
	return make([]bool, len(six))
}

// footParts are the hints of the last row and where each starts.
func footParts(s style.Styles, keys []key.Binding, w int) (parts []string, at []int, of []key.Binding) {
	six, help := inOrder(keys)
	words := footWords(six, help, w)
	x := 0
	for i, k := range six {
		text := s.Key.Render(k.Help().Key)
		if words[i] {
			text += s.Hint.Render(" " + k.Help().Desc)
		}
		parts, at, of = append(parts, text), append(at, x), append(of, k)
		x += ansi.StringWidth(text) + footGap
	}
	if help != nil {
		text := s.Key.Render("?") + s.Hint.Render(" keys")
		parts, at, of = append(parts, text), append(at, w-ansi.StringWidth(text)), append(of, *help)
	}
	return parts, at, of
}

// footRow is the last row, W cells wide.
func footRow(s style.Styles, keys []key.Binding, w int) string {
	parts, at, _ := footParts(s, keys, w)
	row, x := "", 0
	for i, p := range parts {
		if at[i] < x {
			continue // no room for ? beside the keys
		}
		row += strings.Repeat(" ", at[i]-x) + p
		x = at[i] + ansi.StringWidth(p)
	}
	return ansi.Truncate(row, w, "")
}

// footAt is the hint under column X of the last row.
func footAt(s style.Styles, keys []key.Binding, w, x int) (key.Binding, bool) {
	parts, at, of := footParts(s, keys, w)
	for i, p := range parts {
		if x >= at[i] && x < at[i]+ansi.StringWidth(p) {
			return of[i], true
		}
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
