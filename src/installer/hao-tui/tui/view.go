package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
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

// header is the frame's first row: the small wordmark, the page, and the release at the right. In a window without the
// menu column the pages are here instead. While a job runs behind another page it says how far that is.
func (m *UI) header() string {
	s := m.look.s
	name := " " + smallName(&m.look)
	if m.lay.side {
		name += "  " + s.Title.Render(pageNames[m.page])
	} else {
		name += " "
		for i := range pageNames {
			name += " " + m.tab(page(i))
		}
	}
	right := []string{m.o.Version}
	if m.o.Note != "" {
		right = []string{m.o.Note + "   " + m.o.Version, m.o.Version}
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
	// at the foot the four sources' mark with the theme's name; the release is in the header
	foot := []string{" " + rule(&m.look, 4, 1, "■") + s.Muted.Render(" "+m.look.theme.Name)}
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
		return m.makePage(r)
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

// makePage is Make installer in its bands: the opening on the first step and the rail on the others, the facts, the work
// (the step's own, or the job's), the next. While the job runs, the job has the page under the rail.
func (m *UI) makePage(r *run) []string {
	o, f, wk, n := m.makeBands()
	head := []string{m.make.rail(m, m.lay.w)}
	if o > 0 {
		head = m.opening()
	}
	if r.running() {
		return column(m.lay.h, head, r.view(m, m.lay.h-len(head)-1))
	}
	var facts, work, nb []string
	if f > 0 {
		facts = factsBand(m.look.s, m.lay, m.makeFacts(r))
	}
	if r != nil {
		work = r.view(m, wk)
	} else {
		work = m.make.view(m, wk)
	}
	if n > 0 {
		nb = m.makeNext(r).band(m.look.s, m.lay.w)
	}
	return column(m.lay.h, head, facts, fit(work, m.lay.w, wk, ""), nb)
}

// workTop is the first row of the Make page's work band, from the page's top.
func (m *UI) workTop() int {
	r := m.run
	if r != nil && r.page != pageMake {
		r = nil
	}
	o, f, _, _ := m.makeBands()
	y := 2 // the rail and a blank row
	if o > 0 {
		y = o + 1
	}
	if r.running() {
		return y
	}
	if f > 0 {
		y += f + 1
	}
	return y
}

// makeBands are the rows of Make installer's bands (see bands): the opening, the facts, the work and the next. The rail,
// on the steps after the first, takes the opening's place: one row.
func (m *UI) makeBands() (o, f, wk, n int) {
	r := m.run
	if r != nil && r.page != pageMake {
		r = nil
	}
	facts, more := len(factsBand(m.look.s, m.lay, m.makeFacts(r))) > 0, m.makeNext(r).there()
	least := 12
	if m.lay.right == 0 { // in one column the stack's strip is under the step's panel: the panel keeps its twelve rows
		least += narrowStack(0) + 1
	}
	if _, _, _, n := bandRows(m.lay.h-2, false, facts, more, least); more && n == 0 {
		least = 12 // not at the action's cost
	}
	if m.make.stage == stageMac && r == nil {
		if o, f, wk, n = bandRows(m.lay.h, true, facts, more, least); o > 0 {
			return o, f, wk, n
		}
	}
	_, f, wk, n = bandRows(m.lay.h-2, false, facts, more, least) // the rail, and a blank row
	return 0, f, wk, n
}

// workRows are the rows of the Make page's work band.
func (m *UI) workRows() int {
	_, _, wk, _ := m.makeBands()
	return wk
}

// opening is the first step's top, the earlier Home's: the large wordmark in its gradient, the four sources' strip
// under it, and one line naming the sources with their versions.
func (m *UI) opening() []string {
	s, ww := m.look.s, ansi.StringWidth(wordmark[0])
	var out []string
	for _, r := range wordmark {
		out = append(out, glow(&m.look, r, ww, -10))
	}
	out = append(out, rule(&m.look, ww, 1, "▀"))
	line := legend(&m.look, 1)
	if versions := m.sources(); ansi.StringWidth(versions) <= m.lay.w {
		line = versions
	}
	return append(out, s.Base.Render(line))
}

// sources is the four sources by name, each with its colour and its version as the release says it.
func (m *UI) sources() string {
	l := &m.look
	versions := map[string]string{}
	for _, r := range m.o.Tools.Release() {
		versions[r.Label] = r.Value
	}
	var parts []string
	for i, n := range engine.OriginNames[:len(l.theme.Origins)] {
		part := ink(l, l.theme.Origins[i]).Render(l.s.Glyphs.Swatch) + " " + l.s.Title.Render(sentence(n))
		if v := strings.TrimPrefix(versions[sentence(n)], "macOS "); v != "" {
			part += l.s.Muted.Render(" " + v)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "   ")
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
