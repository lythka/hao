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

// Everything the mouse can do has a key, and a click does what the arrows and enter do: a click on a row moves the cursor
// there, a second click on it is enter, and a click on a hint of the last row presses its key.

// hit is a place of a pane that can be clicked, from the page's first row and column.
type hit struct {
	id      string
	x, y, w int
	h       int // rows; 0 is one
}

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
		if b, ok := footAt(m.look.s, m.footKeys(), m.w-2, x-1); ok {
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
	case "row": // a row of a pane's list: the first click chooses it, the second is enter
		m.toMenu(false)
		return m.pickRow(n)
	}
	return nil
}

// pickRow is a click on the row ID of the open pane.
func (m *UI) pickRow(id string) tea.Cmd {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	switch m.page {
	case pageConfigure:
		if m.configure.rows.id() == id {
			return m.configure.key(m, enter)
		}
		m.configure.rows.to(id)
	case pageUpdate:
		if m.updates.rows.id() == id {
			return m.updates.key(m, enter)
		}
		m.updates.rows.to(id)
	case pageNetBoot:
		if m.netboot.rows.id() == id {
			return m.netboot.key(m, enter)
		}
		m.netboot.rows.to(id)
	case pageImages:
		return m.images.pick(m, id)
	}
	return nil
}

// targets are the places of the screen that can be clicked, as layers nobody sees.
func (m *UI) targets() []*lipgloss.Layer {
	at := func(id string, x, y, w, h int) *lipgloss.Layer {
		return lipgloss.NewLayer(lipgloss.NewStyle().Width(w).Height(h).Render("")).X(x).Y(y).ID(id)
	}
	l := m.lay
	var out []*lipgloss.Layer
	x := 1 + ansi.StringWidth("hao") + 1
	for i, n := range pageNames {
		id := fmt.Sprintf("page:%d", i)
		if l.side {
			out = append(out, at(id, 0, top+menuRow(page(i)), menuW, 1))
			continue
		}
		x++
		out = append(out, at(id, x, 0, ansi.StringWidth(n)+2, 1))
		x += ansi.StringWidth(n) + 2
	}
	var hits []hit
	switch m.page {
	case pageConfigure:
		_, hits = m.configure.draw(m, l.h)
	case pageUpdate:
		_, hits = m.updates.draw(m, l.h)
	case pageNetBoot:
		_, hits = m.netboot.draw(m, l.h)
	case pageImages:
		_, hits = m.images.draw(m, l.h)
	}
	if r := m.run; r != nil && r.page == m.page {
		hits = nil
	}
	for _, h := range hits {
		out = append(out, at("row:"+h.id, l.x+h.x, top+h.y, h.w, max(1, h.h)))
	}
	y := top
	if m.page == pageMake && (m.run == nil || m.run.installer()) {
		y += m.workTop()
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
		if _, _, wk, n := m.makeBands(); n > 0 { // the next band's action
			out = append(out, at("go", l.x, y+wk+1, l.w, nextH))
		}
	}
	return out
}

// pickerHits are the rows of P as drawn from row Y and column X of the page, W wide, each STRIDE rows (0: as P draws
// them by itself).
func pickerHits(p *picker, x, y, w int, stride ...int) []hit {
	var out []hit
	step := p.stride()
	if len(stride) > 0 && stride[0] > 0 {
		step = stride[0]
	}
	for i, r := range p.rows { // a pane's list is drawn whole (picker.fitted)
		out = append(out, hit{r.id, x, y + i*step, w, max(1, step-1)}) // the row and the line under it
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

// wheel scrolls what can be scrolled: a dialog, the log, the plan, a pane's list.
func (m *UI) wheel(msg tea.MouseWheelMsg) tea.Cmd {
	by := 1
	if msg.Button == tea.MouseWheelUp {
		by = -1
	}
	switch {
	case m.dialog.Top() != nil:
		return m.answer(msg)
	case m.run != nil && m.run.page == m.page:
		if m.run.showLog {
			m.run.log.wheel(msg.Button, m.lay.h-4)
		}
	case m.page == pageMake && m.make.stage == stagePlan:
		m.plan, _ = m.plan.Update(msg)
	case m.page == pageConfigure:
		m.configure.rows.move(by)
	case m.page == pageUpdate:
		m.updates.rows.move(by)
	}
	return nil
}
