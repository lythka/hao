package tui

import (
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

// footKeys are the hints of the last row.
func (m *UI) footKeys() []key.Binding { return append(m.pageKeys(), m.appKeys()...) }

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
		return []key.Binding{dialog.Key("↑↓", "scroll", "up", "down"), dialog.Key("end", "follow the newest"), dialog.Key("l", "close the log")}
	}
	log := dialog.Key("l", "show the log")
	switch {
	case !r.done:
		return []key.Binding{log, dialog.Key("x", "stop")}
	case r.installer() && r.err != nil:
		return []key.Binding{dialog.Key("enter", "try again"), dialog.Key("c", "copy this"), log}
	case r.installer():
		return []key.Binding{dialog.Key("enter", "make another one"), log}
	}
	return []key.Binding{dialog.Key("enter", "go back"), log}
}

// appKeys are the keys every page has.
func (m *UI) appKeys() []key.Binding {
	return []key.Binding{dialog.Key("ctrl+k", "commands"), dialog.Key("q", "quit"), dialog.Key("tab", "next page"), dialog.Key("?", "keys")}
}

func (m *UI) fullKeys() [][]key.Binding {
	return [][]key.Binding{m.pageKeys(), append(m.appKeys(), dialog.Key("shift+tab", "previous page"), dialog.Key("ctrl+c", "stop and quit"))}
}
