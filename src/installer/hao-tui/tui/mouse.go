package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// Everything the mouse can do has a key, and the keys on the screen are what can be clicked: a click on a hint presses it.

// click does what is under the pointer.
func (m *UI) click(x, y int) tea.Cmd {
	if m.splash != nil || !m.lay.fits {
		return nil
	}
	if m.dialog.Top() != nil {
		if b, ok := m.dialog.KeyAt(m.look.s, m.w, m.h, x, y); ok {
			return m.press(b)
		}
		return nil
	}
	if y == m.h-1 {
		if b, ok := dialog.KeyIn(m.look.s, m.footKeys(), m.w-2, x-1); ok {
			return m.press(b)
		}
		return nil
	}
	what, n, _ := strings.Cut(lipgloss.NewCompositor(m.targets()...).Hit(x, y).ID(), ":")
	i, _ := strconv.Atoi(n)
	switch what {
	case "page":
		m.toMenu(false)
		return m.open(page(i))
	case "file":
		m.toMenu(false)
		m.run.toFile(files(&m.run.board), i)
	case "layer":
		m.toMenu(false)
		m.run.toLayer(m.run.board.Layers(), i)
	case "option":
		return m.make.pick(m, i)
	case "go":
		return m.press(dialog.Key("enter", ""))
	}
	return nil
}

// targets are the places of the open page that can be clicked, as layers nobody sees.
func (m *UI) targets() []*lipgloss.Layer {
	at := func(id string, x, y, w, h int) *lipgloss.Layer {
		return lipgloss.NewLayer(lipgloss.NewStyle().Width(w).Height(h).Render("")).X(x).Y(y).ID(id)
	}
	l := m.lay
	var out []*lipgloss.Layer
	x := 1 + ansi.StringWidth("hao") + 2
	for i, n := range pageNames {
		id := fmt.Sprintf("page:%d", i)
		if l.side {
			out = append(out, at(id, 0, top+1+i, menuW, 1))
			continue
		}
		out = append(out, at(id, x+1, 0, len(n)+2, 1))
		x += len(n) + 3
	}
	y := top
	if m.page == pageMake && (m.run == nil || m.run.installer()) {
		y += 2 // the steps
	}
	switch r := m.run; {
	case r.running() && r.page == m.page && !r.showLog:
		get, layers, _, z := r.parts(l, l.h-(y-top))
		y += z.head
		if rows, each := stackH(len(layers), z.stack); rows > 0 {
			x, at0 := l.x, y
			switch {
			case l.right > 0:
				x += l.left + gutter
			case z.files > 0:
				at0 += z.files + 1 + z.about + 1
			}
			for i := range layers {
				from := (len(layers) - 1 - i) * each / 2
				out = append(out, at(fmt.Sprintf("layer:%d", i), x, at0+from, l.about(), max(1, each/2)))
			}
		}
		if z.files > 0 {
			if z.panel {
				y++
			}
			_, of := fileRows(&m.look, get, r.file(get), l.left, z.fileRows(), true, "", m.clock)
			for row, i := range of {
				if i >= 0 {
					out = append(out, at(fmt.Sprintf("file:%d", i), l.x, y+row, l.left, 1))
				}
			}
		}
	case m.page == pageMake && r == nil:
		for i, row := range m.make.options() {
			out = append(out, at(fmt.Sprintf("option:%d", i), l.x, y+row, l.left, 1))
		}
		if m.make.stage == stagePlan && m.make.ready() {
			over := m.plan.Height() + 2 + 1 // the panel and a blank row
			if m.plan.TotalLineCount() > m.plan.Height() {
				over++
			}
			out = append(out, at("go", l.x, y+over, l.left, lipgloss.Height(m.make.action(m))))
		}
	}
	return out
}

// press is the key of the hint B. A hint for several keys has none of its own.
func (m *UI) press(b key.Binding) tea.Cmd {
	if len(b.Keys()) != 1 {
		return nil
	}
	name := b.Keys()[0]
	k := tea.Key{Text: name}
	if c, ok := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "end": tea.KeyEnd, "space": tea.KeySpace}[name]; ok {
		k = tea.Key{Code: c}
	} else if c, ok := strings.CutPrefix(name, "ctrl+"); ok {
		k = tea.Key{Code: []rune(c)[0], Mod: tea.ModCtrl}
	} else {
		k.Code = []rune(name)[0]
	}
	return m.key(tea.KeyPressMsg(k))
}

// wheel scrolls what can be scrolled: a dialog, the log, the plan.
func (m *UI) wheel(msg tea.MouseWheelMsg) tea.Cmd {
	switch {
	case m.dialog.Top() != nil:
		return m.answer(msg)
	case m.run != nil && m.run.page == m.page:
		if m.run.showLog {
			m.run.log.wheel(msg.Button, m.lay.h-4)
		}
	case m.page == pageMake && m.make.stage == stagePlan:
		m.plan, _ = m.plan.Update(msg)
	}
	return nil
}
