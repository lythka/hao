package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// View implements tea.Model.
func (m *UI) View() tea.View {
	text, cursor := m.render()
	v := tea.NewView(text)
	v.AltScreen = true
	v.Cursor = cursor
	v.WindowTitle = "hao"
	v.ReportFocus = true // a job that ends, or asks, while the window is behind others says so
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	if !m.look.s.NoColor {
		v.BackgroundColor = lipgloss.Color(m.look.s.Tokens.BG)
	}
	if r := m.run; r != nil {
		st := &tea.ProgramStatus{App: "hao", Title: r.task.Plan.Title, State: tea.ProgramStateWorking}
		switch {
		case r.done && r.err == nil:
			st.State = tea.ProgramStateDone
		case r.done:
			st.State = tea.ProgramStateError
		case m.dialog.Get(dialog.PasswordID) != nil || m.yesno != nil:
			st.State, st.Message = tea.ProgramStateBlocked, "hao has a question"
		}
		v.ProgramStatus = st
		if !r.done {
			v.WindowTitle = "hao: " + r.task.Plan.Title
			v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, int(r.board.Fraction()*100))
		}
	}
	return v
}

// render is the screen, exactly as wide and as high as the window, and where its cursor is.
func (m *UI) render() (string, *tea.Cursor) {
	s := m.look.s
	if m.w <= 0 || m.h <= 0 {
		return "", nil
	}
	if !m.lay.fits {
		return s.Ground(strings.Join(fit(m.slate(), m.w, m.h, ""), "\n"), m.w, m.h, s.Tokens.BG), nil
	}
	if m.splash != nil {
		return s.Ground(strings.Join(m.splash.view(&m.look, m.w, m.h, m.o.Version), "\n"), m.w, m.h, s.Tokens.BG), nil
	}
	l := m.lay
	body := fit(m.body(), l.w, l.h, s.Glyphs.Ellipsis)
	rows := []string{m.header(), rule(&m.look, m.w, 1, "▔")}
	if l.side {
		line := s.Separator.Render(s.Glyphs.VRule)
		for i, side := range fit(m.menu(l.h), menuW, l.h, "") {
			rows = append(rows, side+" "+line+" "+body[i])
		}
	} else {
		for _, r := range body {
			rows = append(rows, "  "+r)
		}
	}
	foot := s.Info.Render(" " + ansi.Truncate(m.notice, m.w-2, s.Glyphs.Ellipsis))
	if m.notice == "" {
		foot = " " + dialog.Keys(s, m.footKeys(), m.w-2)
	}
	if m.dialog.Top() != nil {
		foot = ""
		if !l.side && s.NoColor { // nothing can be dimmed: the rest would be scraps of words
			rows = rows[:top]
		}
	}
	for len(rows) < m.h-1 {
		rows = append(rows, "")
	}
	rows = append(rows, foot)
	return m.dialog.Draw(s.Ground(strings.Join(rows, "\n"), m.w, m.h, s.Tokens.BG), s, m.w, m.h)
}

// header is the app's name and this Mac. While a job runs behind another page it says how far that is.
func (m *UI) header() string {
	s := m.look.s
	name := " " + smallName(&m.look)
	right := m.o.Mac
	if m.run.running() && m.run.page != m.page {
		right = strings.Join([]string{m.run.task.Plan.Title, percent(m.run.board.Fraction()), m.run.time(m)}, "   ")
	}
	if m.lay.side {
		name += s.Muted.Render("  macOS 27 for Intel Macs")
	} else {
		name += "  "
		for i, n := range pageNames {
			name += " " + m.tab(page(i)).Render(" "+n+" ")
		}
		if right == m.o.Mac {
			right = m.o.Version
		}
	}
	if m.o.Note != "" {
		name += s.Muted.Render("  ·  ") + s.Warning.Render(m.o.Note)
	}
	return spread(name, s.Muted.Render(right+" "), m.w)
}

// tab is how a page's name looks in a narrow window's header.
func (m *UI) tab(p page) lipgloss.Style {
	switch {
	case p == m.page && m.inMenu:
		return m.look.s.Action
	case p == m.page:
		return m.look.s.Selected
	}
	return m.look.s.Muted
}

// menu is the three pages, and the release at its foot. Its marker glides to the page that is open, and the page's row is
// filled while the menu has the keys.
func (m *UI) menu(h int) []string {
	s := m.look.s
	at := int(m.marker.pos + 0.5)
	out := []string{""}
	for i, n := range pageNames {
		st, mark := s.Muted, " "
		if page(i) == m.page {
			if st = s.Title; m.inMenu {
				st = s.Selected
			}
		}
		if i == at {
			mark = s.Focus.Render(s.Glyphs.Focus)
		}
		out = append(out, mark+st.Render(cell(s.Glyphs, " "+n, menuW-1, false)))
	}
	foot := []string{s.Base.Render(" " + m.o.Version), s.Muted.Render(" " + m.o.Channel)}
	for len(out)+len(foot) < h {
		out = append(out, "")
	}
	return append(out, foot...)
}

// body is the open page: its job while there is one.
func (m *UI) body() []string {
	r := m.run
	if r != nil && r.page != m.page {
		r = nil
	}
	if m.page == pageMake && (r == nil || r.installer()) {
		head := []string{m.make.rail(m, m.lay.w), ""}
		if r != nil {
			return append(head, r.view(m, m.lay.h-len(head))...)
		}
		return append(head, m.make.view(m, m.lay.h-len(head))...)
	}
	switch {
	case r != nil:
		return r.view(m, m.lay.h)
	case m.page == pageImages:
		return m.images.view(m, m.lay.h)
	}
	return m.netboot.view(m, m.lay.h)
}

// slate is the screen of a window that is too small: what to do, and what ctrl+c does.
func (m *UI) slate() []string {
	text := fmt.Sprintf("Make this window larger. hao needs %d by %d.", minW, minH)
	stop := "ctrl+c quits"
	if m.run.running() {
		stop = "hao is working. ctrl+c stops it"
		if d := m.dialog.Get("leave"); d != nil {
			stop = "ctrl+c again stops hao and quits"
		}
	}
	if m.leaving {
		stop = "Stopping"
	}
	out := wrap(text, m.w)
	return append(out, wrap(stop, m.w)...)
}
