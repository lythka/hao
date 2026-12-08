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
	if l.side {
		body = joinBeside(fit(m.menu(), menuW-1, l.h, ""), body, menuW)
	}
	foot := ""
	if m.dialog.Top() == nil {
		foot = dialog.Keys(s, m.footKeys(), l.inner())
	}
	rows := []string{m.header(), sources(&m.look, l.inner(), m.far())}
	rows = append(append(rows, make([]string, l.top-len(rows))...), body...)
	rows = append(rows, s.Info.Render(ansi.Truncate(m.notice, l.inner(), s.Glyphs.Ellipsis)), foot)
	if m.dialog.Top() != nil && !l.side && s.NoColor { // nothing can be dimmed: the rest would be scraps of words
		rows = rows[:2]
	}
	pad := strings.Repeat(" ", l.x+2)
	for i := range rows {
		rows[i] = pad + rows[i]
	}
	return m.dialog.Draw(s.Ground(strings.Join(rows, "\n"), m.w, m.h, s.Tokens.BG), s, m.w, m.h)
}

// far is how much of the line under the header is filled: the whole job while it runs, and all of it otherwise.
func (m *UI) far() float64 {
	if m.run == nil || m.run.done && m.run.err == nil {
		return 1
	}
	return m.run.board.Fraction()
}

func (m *UI) header() string {
	s := m.look.s
	name := smallName(&m.look)
	right := s.Muted.Render(strings.TrimSpace(m.o.Version + "  " + m.o.Note))
	if m.run.running() {
		how := span(m.clock.Sub(m.run.board.Began)) + " so far"
		if t := left(&m.run.board, m.clock); t != "" {
			how = t
		}
		right = s.Title.Render(fmt.Sprintf("%d%%", int(m.run.board.Fraction()*100))) + s.Base.Render("  "+how)
	}
	if m.lay.side {
		return spread(name+s.Muted.Render("  macOS 27 for Intel Macs"), right, m.lay.inner())
	}
	for i, n := range pageNames {
		st, mark := s.Muted, " "
		if page(i) == m.page {
			st, mark = s.Title, s.Focus.Render(s.Glyphs.Focus)
		}
		name += "   " + mark + st.Render(n) + m.working(page(i))
	}
	return spread(name, right, m.lay.inner())
}

// menu is the three pages. Its marker glides to the one that is open.
func (m *UI) menu() []string {
	s := m.look.s
	at := int(m.marker.pos + 0.5)
	var out []string
	for i, n := range pageNames {
		st, mark := s.Muted, " "
		if page(i) == m.page {
			st = s.Title
		}
		if i == at {
			mark = s.Focus.Render(s.Glyphs.Focus)
		}
		out = append(out, mark+st.Render(" "+n)+m.working(page(i)))
	}
	return out
}

// working marks the page whose job runs while another page is shown.
func (m *UI) working(p page) string {
	if !m.run.running() || m.run.page != p || m.page == p {
		return ""
	}
	return " " + m.spin.View()
}

// body is the open page: its job while there is one.
func (m *UI) body() []string {
	r := m.run
	if r != nil && r.page != m.page {
		r = nil
	}
	if m.page == pageMake && (r == nil || r.installer()) {
		rail, h := m.make.rail(m, m.lay.w), m.lay.h-2
		if r != nil {
			return append([]string{rail, ""}, r.view(m, h)...)
		}
		return append([]string{rail, ""}, m.make.view(m, h)...)
	}
	switch {
	case r != nil:
		return r.view(m, m.lay.h)
	case m.page == pageImages:
		return m.images.view(m, m.lay.h)
	}
	return m.netboot.view(m)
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
