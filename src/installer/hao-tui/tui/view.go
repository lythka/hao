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
	foot := s.Base.Render(" " + ansi.Truncate(m.notice, m.w-2, s.Glyphs.Ellipsis))
	if m.notice == "" {
		foot = " " + footRow(s, m.footKeys(), m.w-2)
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

// header is the app's name, the pages when the menu is not a column of its own, and the release. While a job runs behind
// another page it says how far that is instead.
func (m *UI) header() string {
	s := m.look.s
	name := " " + smallName(&m.look)
	if !m.lay.side {
		name += " "
		for i := range pageNames {
			name += " " + m.tab(page(i))
		}
	}
	right := []string{m.o.Version} // the release is said once: at the menu's foot, or here when the menu is in the header
	if m.lay.side {
		right = []string{""}
	}
	if m.o.Note != "" {
		right = append([]string{strings.TrimSpace(m.o.Note + "   " + right[0])}, right...)
	}
	if m.run.running() && m.run.page != m.page {
		right = []string{strings.Join([]string{m.run.task.Plan.Title, percent(m.run.board.Fraction()), m.run.time(m)}, "   ")}
	}
	for _, r := range right {
		if row := spread(name, s.Muted.Render(r+" "), m.w); row != name {
			return row
		}
	}
	return name
}

// tab is a page's name in a narrow window's header: the open one bright, and filled while the menu has the keys.
func (m *UI) tab(p page) string {
	s, n := m.look.s, " "+pageNames[p]+" "
	switch {
	case p == m.page && m.inMenu:
		return s.Selected.Render(n)
	case p == m.page: // underlined too: without colour, bold alone is easy to miss
		return s.Title.Underline(true).Render(n)
	}
	return s.Muted.Render(n)
}

// menuRow is the row of page P in the menu, from its top: the last two are apart from the first three.
func menuRow(p page) int {
	if p >= pageConfigure {
		return 1 + int(p) + 1
	}
	return 1 + int(p)
}

// menu is the pages. Its marker glides to the page that is open, and the page's row is filled while the menu has the keys.
func (m *UI) menu(h int) []string {
	s := m.look.s
	at := int(m.marker.pos + 0.5)
	out := make([]string, max(h, menuRow(pageUpdate)+1))
	for i, n := range pageNames {
		p := page(i)
		st, mark := s.Muted, " "
		if p == m.page {
			if st = s.Title; m.inMenu {
				st = s.Selected
			}
		}
		if menuRow(p)-1 == at {
			mark = s.Focus.Render(s.Glyphs.Focus)
		}
		out[menuRow(p)] = mark + st.Render(cell(s.Glyphs, " "+n, menuW-1, false))
	}
	// at the foot the release, whether it is signed, and the four sources' mark with the theme's name
	signed := "not signed"
	if m.o.Tools.Signed() {
		signed = "signed"
	}
	foot := []string{s.Muted.Render(" Release"), s.Base.Render(" " + m.o.Version), s.Muted.Render(" " + signed), "",
		" " + rule(&m.look, 4, 1, "■") + s.Muted.Render(" "+m.look.theme.Name)}
	if h-len(foot) > menuRow(pageUpdate) {
		copy(out[h-len(foot):], foot)
	}
	return out[:h]
}

// body is the open page: its job while there is one.
func (m *UI) body() []string {
	r := m.run
	if r != nil && r.page != m.page {
		r = nil
	}
	if m.page == pageMake && (r == nil || r.installer()) {
		head := append(m.firstBand(), m.make.rail(m, m.lay.w), "")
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
	case m.page == pageConfigure:
		return m.configure.view(m, m.lay.h)
	case m.page == pageUpdate:
		return m.updates.view(m, m.lay.h)
	}
	return m.netboot.view(m, m.lay.h)
}

// firstBand is the band over the first question, in the rows the question and its panel leave.
func (m *UI) firstBand() []string {
	if m.page != pageMake || m.run != nil || m.make.stage != stageMac || m.lay.w <= 0 {
		return nil
	}
	natural := m.make.view(m, 1000)
	for len(natural) > 0 && strings.TrimSpace(ansi.Strip(natural[len(natural)-1])) == "" {
		natural = natural[:len(natural)-1]
	}
	return m.band(m.lay.h - 2 - len(natural) - 1)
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
