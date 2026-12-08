package ui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/list"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// wide is the width from which a stage sets a detail panel beside its question.
const wide = 100

// View is the one place terminal modes are declared.
func (m *Model) View() tea.View {
	v := tea.NewView(m.Render())
	v.AltScreen = true
	v.WindowTitle = "hao create-installer"
	if m.stage == StageRun {
		v.WindowTitle += " · " + m.activeName()
		if done, total := m.overall(); total > 0 {
			v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, int(done*100/total))
		} else {
			v.ProgressBar = &tea.ProgressBar{State: tea.ProgressBarIndeterminate}
		}
	}
	if !m.s.NoColor {
		v.BackgroundColor = m.s.Base.GetBackground()
		v.ForegroundColor = m.s.Base.GetForeground()
	}
	return v
}

// Render returns exactly w×h cells: the installer's body, as the hao app shows it.
func (m *Model) Render() string {
	if m.w == 0 || m.h == 0 {
		return ""
	}
	return m.Body(m.w, m.h)
}

// Body is the stepper across the top and the current stage under it, with the erase question composed over it.
func (m *Model) Body(w, h int) string {
	s := m.s
	room := h - 2
	var body []string
	switch {
	case m.help:
		body = m.helpRows(w)
	case m.stage == StageMac:
		body = m.macRows(w, room)
	case m.stage == StageDrive:
		body = m.driveRows(w, room)
	case m.stage == StagePlan:
		body = m.planRows(w, room)
	case m.stage == StageRun:
		body = m.runRows(w, room)
	default:
		body = m.endRows(w, room)
	}
	screen := s.Ground(strings.Join(append([]string{m.stepper(w), ""}, body...), "\n"), w, h, s.Tokens.BG)
	if m.erase != nil {
		screen = m.composeErase(screen, w, h)
	}
	return screen
}

// stepper is the five stages in a row, each with its mark and, once answered, the answer, joined by a rail that is
// lit up to where the user is.
func (m *Model) stepper(w int) string {
	s := m.s
	answers := make([]string, len(stageNames))
	if m.stage > StageMac {
		answers[StageMac] = m.choice.Model
		if answers[StageMac] == "" {
			answers[StageMac] = m.choice.Label
		}
	}
	if m.stage > StageDrive && m.driveSel >= 0 && m.driveSel < len(m.drives) {
		answers[StageDrive] = m.drives[m.driveSel].ID
	}
	lit := lipgloss.NewStyle().Foreground(lipgloss.Color(m.s.Tokens.Accent))
	render := func(withAnswers bool, rail int) string {
		var b strings.Builder
		for i, n := range stageNames {
			st, name := engine.Waiting, s.Muted
			switch at := Stage(i); {
			case at < m.stage || (at == StageEnd && m.stage == StageEnd && m.end.OK):
				st, name = engine.OK, s.Base
			case at == m.stage && m.stage == StageEnd:
				st, name = engine.Fail, s.Base
			case at == m.stage:
				st, name = engine.Active, s.Title
			}
			if i > 0 {
				seg := strings.Repeat("━", rail)
				if Stage(i) <= m.stage {
					b.WriteString(lit.Render(" " + seg + " "))
				} else {
					b.WriteString(s.Separator.Render(" " + strings.Repeat("─", rail) + " "))
				}
			}
			b.WriteString(s.Mark(st) + " " + name.Render(n))
			if withAnswers && answers[i] != "" {
				b.WriteString(s.Muted.Render("  " + answers[i]))
			}
		}
		return b.String()
	}
	for _, try := range []struct {
		answers bool
		rail    int
	}{{true, 6}, {true, 3}, {false, 3}, {false, 1}} {
		if line := render(try.answers, try.rail); lipgloss.Width(line) <= w {
			return line
		}
	}
	return render(false, 1)
}

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

// macRows: the question and the image it makes at the left; the Mac it is for, drawn, at the right.
func (m *Model) macRows(w, h int) []string {
	s := m.s
	question := func(w int) []string {
		if m.macQ == nil {
			return nil
		}
		m.macQ.WithWidth(w)
		rows := lines(m.macQ.View())
		if m.typing {
			m.ask.WithWidth(w)
			rows = append(append(rows, ""), lines(m.ask.View())...)
		}
		return rows
	}
	if w < wide {
		return question(w)
	}
	if m.o.Aside == nil {
		return question(w)
	}
	ws := style.Ratio(w, 3, 5, 4)
	right := m.o.Aside(ws[1], 0)
	left := question(ws[0])
	return s.Columns(3, ws, left, right)
}

// driveRows: the drives that may be erased are a huh select; the refused ones are a table under it, each with its
// reason, and are never options. At the right, the chosen drive, drawn, and what it becomes.
func (m *Model) driveRows(w, h int) []string {
	s := m.s
	question := func(w int) []string {
		head := []string{s.Title.Render("Which USB drive?")}
		switch {
		case m.scanning && len(m.drives) == 0:
			return append(head, s.Muted.Render("Looking for drives…"))
		case m.scanErr != "":
			return append(head, s.Mark(engine.Fail)+s.Base.Render(" The drives could not be read: "+m.scanErr), s.Muted.Render("r looks again"))
		case len(m.drives) == 0:
			return append(head, s.Base.Render("No USB drive found. Plug one in, then press r to look again."))
		}
		var rows []string
		if m.driveQ == nil {
			rows = append(head, s.Base.Render("None of these can be erased. Plug in another drive, then press r."))
		} else {
			m.driveQ.WithWidth(w)
			rows = lines(m.driveQ.View())
		}
		var refused [][]string
		for _, d := range m.drives {
			if d.Refusal != "" {
				refused = append(refused, []string{s.Mark(engine.Fail), d.Label(), d.Refusal})
			}
		}
		if len(refused) > 0 {
			rows = append(rows, "", s.Muted.Render("Can't be erased"))
			rows = append(rows, style.Grid(refused, w, lipgloss.NewStyle().Width(2), s.Muted.PaddingRight(3), s.Muted)...)
		}
		return rows
	}
	if w < wide || m.driveQ == nil || m.driveSel < 0 || m.driveSel >= len(m.drives) {
		return question(w)
	}
	ws := style.Ratio(w, 3, 5, 4)
	d := m.drives[m.driveSel]
	o := s.OnSurface()
	cols := ws[1] - 4
	facts := style.Grid([][]string{
		{"Size", engine.HumanSize(d.Bytes) + "  (at least " + engine.HumanSize(m.o.Minimum) + ")"},
		{"Becomes", "HAOBOOT: OpenCore and the Recovery; HAO: hao and the kit"},
		{"Erased", "only after you type " + d.ID},
	}, cols, o.Muted.PaddingRight(3), o.Base)
	// How much of the drive the installer needs: a Bubbles progress bar, as a measure.
	need := 0.0
	if d.Bytes > 0 {
		need = min(1, float64(m.o.Minimum)/float64(d.Bytes))
	}
	meter := m.bar
	meter.SetWidth(cols)
	gauge := []string{"", meter.ViewAs(need), o.Muted.Render(fmt.Sprintf("the installer needs %s of its %s", engine.HumanSize(m.o.Minimum), engine.HumanSize(d.Bytes))), ""}
	right := s.Panel(d.ID, d.Media, append(gauge, facts...), ws[1], 0)
	return s.Columns(3, ws, question(ws[0]), right)
}

// sources is the release's downloads by source, as a bar of cells in the sources' colours and its legend: what the
// installer fetches (files read in place are not counted).
func (m *Model) sources(w int) []string {
	o := m.s.OnSurface()
	b := engine.OriginBytes(m.o.Release)
	var total int64
	for _, n := range b {
		total += n
	}
	if total == 0 {
		return nil
	}
	cols := []lipgloss.Style{}
	for i := 0; i < 4; i++ {
		cols = append(cols, lipgloss.NewStyle().Foreground(m.origin(i)).Background(lipgloss.Color(m.s.Tokens.Surface)))
	}
	cols = append(cols, o.Muted)
	var bar strings.Builder
	used := 0
	for i, n := range b {
		cells := int(float64(n)/float64(total)*float64(w) + 0.5)
		if n > 0 && cells == 0 {
			cells = 1
		}
		cells = min(cells, w-used)
		bar.WriteString(cols[i].Render(strings.Repeat("█", cells)))
		used += cells
	}
	out := []string{o.Base.Render(engine.HumanSize(total) + " of files, by source"), "", bar.String(), bar.String(), ""}
	var legend [][]string
	for i, n := range b {
		if n > 0 {
			legend = append(legend, []string{cols[i].Render("■ ") + o.Base.Render(engine.OriginNames[i]), engine.HumanSize(n)})
		}
	}
	out = append(out, style.Grid(legend, w, lipgloss.NewStyle().Width(16), o.Muted)...)
	if st := engine.Streamed(m.o.Release); len(st) > 0 {
		var names []string
		for _, d := range st {
			names = append(names, d.Name)
		}
		out = append(out, "", lipgloss.NewStyle().Foreground(m.origin(0)).Background(lipgloss.Color(m.s.Tokens.Surface)).Render("■ ")+
			o.Muted.Width(w-2).Render("Read in place, only the parts the build needs: "+strings.Join(names, ", ")))
	}
	return out
}

func (m *Model) planRows(w, h int) []string {
	s := m.s
	d := m.drives[m.driveSel]
	plan := func(w int) []string {
		o := s.OnSurface()
		var rows [][]string
		for _, r := range m.plan {
			rows = append(rows, []string{r.Label, r.Value})
		}
		body := append([]string{""}, style.Grid(rows, w-4, o.Muted.PaddingRight(3), o.Base)...)
		if st := strings.Join(strings.Fields(m.o.Data.Statement), " "); st != "" {
			// The statement whole, as the Python plan shows it, under a heading that says what it is.
			st = strings.TrimPrefix(st, "Reduced security. ")
			body = append(body, "", o.Mark(engine.Warn)+o.Title.Render(" Reduced security"))
			body = append(body, lines(o.Base.Width(w-4).Render(st))...)
		}
		return s.Panel("Plan", "", body, w, 0)
	}
	k := s.Tokens
	button := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2)
	if !s.NoColor {
		button = button.BorderForegroundBlend(lipgloss.Color(k.Warning), lipgloss.Color(k.Error)).BorderBackground(lipgloss.Color(k.BG))
	}
	action := lines(button.Render(s.Action.Render(" enter ") + s.Base.Render("  Erase "+d.ID+" and make the installer")))
	if w < wide {
		return append(append(plan(w), ""), action...)
	}
	ws := style.Ratio(w, 3, 5, 4)
	right := s.Panel("Downloads", "", append([]string{""}, m.sources(ws[1]-4)...), ws[1], 0)
	if m.o.Aside != nil {
		right = append(append(right, ""), m.o.Aside(ws[1], 0)...)
	}
	left := append(append(plan(ws[0]), ""), action...)
	return s.Columns(3, ws, left, right)
}

// runRows is the build: time left as a range from this run's pace, the whole run as an animated Bubbles progress
// bar, the steps as cards, what the running step is on, then the log.
func (m *Model) runRows(w, h int) []string {
	s := m.s
	o := s.OnSurface()
	clock := s.Muted.Render(m.watch.View() + "  ·  " + m.left())
	head := m.banner("Making the installer on "+m.drives[m.driveSel].Label(), w-lipgloss.Width(clock)-2) + "  " + clock
	rows := []string{head, "", m.barView(w), ""}

	// The steps as cards across the width.
	now := m.o.Now()
	n := len(m.steps)
	if n > 0 {
		weights := make([]int, n)
		for i := range weights {
			weights[i] = 1
		}
		ws := style.Ratio(w, 2, weights...)
		var cards [][]string
		for i, st := range m.steps {
			mark, name, took := o.Mark(st.state), o.Muted.Render(st.name), ""
			var detail string
			switch st.state {
			case engine.OK, engine.Fail:
				name, took = o.Base.Render(st.name), st.end.Sub(st.began).Round(time.Second).String()
				detail = o.Muted.Render(st.note)
			case engine.Active:
				mark, name, took = m.spin.View(), o.Title.Render(st.name), now.Sub(st.began).Round(time.Second).String()
				if st.total > 0 {
					bar := m.bar
					bar.SetWidth(ws[i] - 4)
					detail = bar.ViewAs(float64(st.done) / float64(st.total))
				}
			}
			cards = append(cards, s.Panel("", "", []string{mark + " " + name, o.Muted.Render(took), detail}, ws[i], 0))
		}
		rows = append(rows, s.Columns(2, ws, cards...)...)
	}
	if now := m.nowLine(w); now != "" {
		rows = append(rows, "", now)
	}
	rows = append(rows, "")

	// The log: a Bubbles viewport in a panel, the rest of the height.
	logH := h - len(rows)
	if m.quitOK {
		logH--
	}
	if logH >= 5 {
		following := m.logView.AtBottom()
		m.logView.SetWidth(w - 4)
		m.logView.SetHeight(logH - 3)
		if following {
			m.logView.GotoBottom()
		}
		meta := "following"
		if below := m.logView.TotalLineCount() - m.logView.YOffset() - m.logView.VisibleLineCount(); below > 0 {
			meta = fmt.Sprintf("paused, %d lines below · f follows", below)
		}
		rows = append(rows, s.Panel("Log", meta, lines(m.logView.View()), w, logH)...)
	}
	if m.quitOK {
		rows = append(rows, s.Mark(engine.Warn)+s.Base.Render(" press q again to stop safely; the drive is left erased"))
	}
	return rows
}

// nowLine is what the running step is on: the item, how much of how much, and how fast.
func (m *Model) nowLine(w int) string {
	s := m.s
	for _, st := range m.steps {
		if st.state != engine.Active {
			continue
		}
		line := s.Base.Render(st.item)
		if st.total > engine.GB/10 {
			line += s.Muted.Render("   " + engine.HumanSize(st.done) + " of " + engine.HumanSize(st.total))
			if n := len(st.rates); n > 0 {
				line += s.Muted.Render(" · " + engine.HumanSize(int64(st.rates[n-1])) + "/s")
			}
		}
		return line
	}
	return ""
}

// fraction is the whole run's progress: finished steps, plus the running step's own fraction when it has one.
func (m *Model) fraction() float64 {
	if len(m.steps) == 0 {
		return 0
	}
	var f float64
	for _, st := range m.steps {
		switch {
		case st.state == engine.OK:
			f++
		case st.state == engine.Active && st.total > 0:
			f += float64(st.done) / float64(st.total)
		}
	}
	return f / float64(len(m.steps))
}

// endRows: a finished installer as its title, the three things to do next and its facts; a stop as the outcome
// card.
func (m *Model) endRows(w, h int) []string {
	s := m.s
	if !m.end.OK {
		return s.Panel("", "", s.OnSurface().Card(m.end, w-4), w, 0)
	}
	fact := func(label string) string {
		for _, r := range m.end.Facts {
			if r.Label == label {
				return r.Value
			}
		}
		return ""
	}
	d := m.drives[m.driveSel]
	o := s.OnSurface()
	mac, _, _ := strings.Cut(m.choice.Label, " · ")
	mac, _, _ = strings.Cut(mac, " (")
	steps := lines(list.New("Plug it into the "+mac+".", "Hold Option as it starts; choose EFI Boot.",
		"The installer opens by itself.").Enumerator(list.Arabic).EnumeratorStyle(o.Muted.PaddingRight(1)).ItemStyle(o.Base).String())
	title := m.banner(m.end.Title, w)
	if w < wide {
		ws := style.Ratio(w, 2, 1, 1, 1)
		tiles := s.Columns(2, ws,
			s.Tile("Release", fact("Release"), m.o.Release.Release, "", ws[0]),
			s.Tile("Drive", d.ID, d.Media+" · "+engine.HumanSize(d.Bytes), "", ws[1]),
			s.Tile("Time", fact("Time"), "erase, download, prepare, write", "", ws[2]))
		return append(append([]string{title, ""}, tiles...), append([]string{""}, s.Panel("Next", "", append([]string{""}, steps...), w, 0)...)...)
	}
	ws := style.Ratio(w, 2, 5, 2, 2, 2)
	next := s.Panel("Next", "", append([]string{""}, steps...), ws[0], 0)
	hh := len(next)
	row := s.Columns(2, ws, next,
		s.Panel("", "", []string{o.Muted.Render("Release"), o.Title.Render(fact("Release")), o.Muted.Render(m.o.Release.Release)}, ws[1], hh),
		s.Panel("", "", []string{o.Muted.Render("Drive"), o.Title.Render(d.ID), o.Muted.Render(engine.HumanSize(d.Bytes))}, ws[2], hh),
		s.Panel("", "", []string{o.Muted.Render("Time"), o.Title.Render(fact("Time")), o.Muted.Render("erase to written")}, ws[3], hh))
	return append([]string{title, ""}, row...)
}

// banner is TEXT in the sources' gradient between two fields of diagonal hatching that fade from the sources'
// colours into the canvas: the screen's one loud line, for the build and its end.
func (m *Model) banner(text string, w int) string {
	if m.s.NoColor {
		return m.s.Title.Render(text)
	}
	t := m.gradient(text)
	left := 3
	right := max(0, w-lipgloss.Width(t)-left-2)
	field := func(n int, from, to float64) string {
		if n <= 0 {
			return ""
		}
		cols := lipgloss.Blend1D(max(2, n), m.origin(0), m.origin(1), m.origin(2), m.origin(3))
		var b strings.Builder
		for i := 0; i < n; i++ {
			f := from + (to-from)*float64(i)/float64(max(1, n-1))
			shade := lipgloss.Blend1D(11, lipgloss.Color(m.s.Tokens.BG), cols[i])[int(f*10)]
			b.WriteString(lipgloss.NewStyle().Foreground(shade).Render("╱"))
		}
		return b.String()
	}
	return field(left, 0.5, 0.8) + " " + t + " " + field(right, 0.8, 0.12)
}

// gradient is TEXT in bold, its letters blended through the four sources' colours (Lip Gloss Blend1D).
func (m *Model) gradient(text string) string {
	if m.s.NoColor {
		return m.s.Title.Render(text)
	}
	rs := []rune(text)
	cols := lipgloss.Blend1D(max(2, len(rs)), m.origin(0), m.origin(1), m.origin(2), m.origin(3))
	var b strings.Builder
	for i, r := range rs {
		b.WriteString(m.s.Title.Foreground(cols[i]).Render(string(r)))
	}
	return b.String()
}

// helpRows is the ? list: Bubbles help's full view of the keys that do something here.
func (m *Model) helpRows(w int) []string {
	h := help.New()
	h.SetWidth(w)
	h.Styles = help.Styles{FullKey: m.s.Key, FullDesc: m.s.Base, FullSeparator: m.s.Separator}
	return append([]string{m.s.Title.Render("Keys"), ""}, lines(h.FullHelpView(m.Keys().FullHelp()))...)
}

// composeErase draws the erase question (a huh note and input) in the app's one dialog, framed in the one
// gradient, amber into red: amber frames only the one place something is erased.
func (m *Model) composeErase(base string, w, h int) string {
	k := m.s.Tokens
	bw := min(w-6, 68)
	m.erase.form.WithWidth(bw - 6)
	return m.s.Compose(base, m.s.Dialog("", lines(m.erase.form.View()), bw, k.Warning, k.Error, k.Warning), w, h)
}

func (m *Model) activeName() string {
	for _, st := range m.steps {
		if st.state == engine.Active {
			return st.name
		}
	}
	return "starting"
}

// overall is the run's progress as finished steps, for the terminal's own progress indicator.
func (m *Model) overall() (done, total int64) {
	for _, st := range m.steps {
		total++
		if st.state == engine.OK {
			done++
		}
	}
	return done, total
}
