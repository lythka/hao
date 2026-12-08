package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// commands is everything the app can do from here, by name.
func (m *UI) commands() dialog.Dialog {
	items := []dialog.Item{{ID: "make", Title: "Make installer"}, {ID: "images", Title: "Images"}, {ID: "netboot", Title: "NetBoot"}}
	if m.run != nil {
		items = append(items, dialog.Item{ID: "log", Title: "Show the log", Hint: "l"})
	}
	if m.run.running() {
		items = append(items, dialog.Item{ID: "stop", Title: "Stop the running job", Hint: "x"})
	}
	motion := "Turn motion off"
	if !m.look.motion {
		motion = "Turn motion on"
	}
	mouse := "Turn the mouse off, to select text"
	if !m.mouse {
		mouse = "Turn the mouse on"
	}
	items = append(items, dialog.Item{ID: "release", Title: "About this release"}, dialog.Item{ID: "verify", Title: "Verify the release"},
		dialog.Item{ID: "report", Title: "Make a report for an issue"}, dialog.Item{ID: "theme", Title: "Change the theme", Hint: m.look.theme.Name},
		dialog.Item{ID: "motion", Title: motion}, dialog.Item{ID: "mouse", Title: mouse}, dialog.Item{ID: "licences", Title: "Show the licences"},
		dialog.Item{ID: "keys", Title: "Show the keys", Hint: "?"}, dialog.Item{ID: "quit", Title: "Quit hao", Hint: "q"})
	return dialog.NewList("commands", "Commands", "run it", items, "make", true)
}

// command runs the command ID.
func (m *UI) command(id string) tea.Cmd {
	switch id {
	case "make":
		return m.open(pageMake)
	case "images":
		return m.open(pageImages)
	case "netboot":
		return m.open(pageNetBoot)
	case "log":
		m.run.showLog = true
		return m.open(m.run.page)
	case "stop":
		if m.run.running() {
			m.askLeave(false)
		}
	case "release":
		m.dialog.Push(&dialog.Reader{Name: "release", Title: "Release " + m.o.Version, Text: func(s style.Styles, w int) []string {
			return append(append(rows(s, m.o.Tools.Release(), w), ""), s.Markdown(m.o.Tools.About(), w)...)
		}})
	case "verify":
		return m.begin(m.o.Tools.Verify(), m.toolPage())
	case "report":
		return m.begin(m.o.Tools.Report(), m.toolPage())
	case "theme":
		var items []dialog.Item
		for _, th := range theme.All() {
			items = append(items, dialog.Item{ID: th.ID, Title: th.Name, Swatch: th.Origins[:]})
		}
		m.dialog.Push(dialog.NewList("theme", "Theme", "use it", items, m.look.theme.ID, false))
	case "motion":
		m.look.motion = !m.look.motion
		m.setSpinner()
		m.notice = "Motion is off"
		if m.look.motion {
			m.notice = "Motion is on"
		}
		return m.save()
	case "mouse":
		m.mouse = !m.mouse
		m.notice = "The mouse selects text"
		if m.mouse {
			m.notice = "The mouse works in hao"
		}
	case "licences":
		m.dialog.Push(&dialog.Reader{Name: "licences", Title: "Licences", Text: func(s style.Styles, w int) []string {
			return strings.Split(s.Base.Width(w).Render(m.o.Tools.Licences()), "\n")
		}})
	case "keys":
		m.dialog.Push(&dialog.Help{Groups: m.fullKeys()})
	case "quit":
		return m.quit()
	}
	return nil
}

// toolPage is where a job from the command list is shown: the page the person is on.
func (m *UI) toolPage() page { return m.page }

// footKeys are the hints of the last row: five that are useful here, and the key that shows them all.
func (m *UI) footKeys() []key.Binding {
	keys := m.pageKeys()
	if m.inMenu {
		keys = []key.Binding{dialog.Key("↑↓", "open a page", "up", "down"), dialog.Key("enter", "go to it")}
	}
	first := min(4, len(keys))
	keys = slices.Concat(keys[:first], []key.Binding{dialog.Key("tab", "next pane")}, keys[first:], []key.Binding{dialog.Key("q", "quit")})
	for n := min(5, len(keys)); ; n-- {
		row := append(keys[:n:n], dialog.Key("?", "keys"))
		if n == 0 || dialog.Fits(m.look.s, row, m.w-2) {
			return row
		}
	}
}

// pageKeys are the keys that do something on this page now, the most useful first.
func (m *UI) pageKeys() []key.Binding {
	if r := m.run; r != nil && r.page == m.page {
		return r.keys()
	}
	switch m.page {
	case pageMake:
		return m.make.keys()
	case pageImages:
		return m.images.keys()
	}
	return m.netboot.keys(m)
}

func (r *run) keys() []key.Binding {
	if r.showLog {
		return []key.Binding{dialog.Key("↑↓", "scroll", "up", "down"), dialog.Key("end", "newest"), dialog.Key("esc", "close the log")}
	}
	log := dialog.Key("l", "log")
	switch {
	case !r.done:
		out, get := []key.Binding{dialog.Key("↑↓", "choose", "up", "down")}, files(&r.board)
		if !r.inStack(get) {
			if v := get[r.file(get)].verb(); v != "" {
				out = append(out, dialog.Key("space", v))
			}
		}
		if ids, resume := r.all(get); len(ids) > 0 {
			all := "pause all"
			if resume {
				all = "resume all"
			}
			out = append(out, dialog.Key("p", all))
		}
		return append(out, dialog.Key("x", "stop"), log)
	case r.installer() && r.err != nil:
		return []key.Binding{dialog.Key("enter", "try again"), dialog.Key("c", "copy"), log}
	case r.installer():
		return []key.Binding{dialog.Key("enter", "make another"), log}
	}
	return []key.Binding{dialog.Key("enter", "go back"), log}
}

func (m *UI) fullKeys() [][]key.Binding {
	return [][]key.Binding{m.pageKeys(), append([]key.Binding{dialog.Key("tab", "next pane")}, dialog.Key("1 2 3", "open a page", "1", "2", "3"), dialog.Key("ctrl+k", "commands"), dialog.Key("q", "quit"), dialog.Key("ctrl+c", "stop and quit"))}
}
