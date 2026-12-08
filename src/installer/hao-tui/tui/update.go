package tui

import (
	"cmp"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// updatePage is this release: whether it is signed and whole, whether there is a newer one, and the jobs that check it.
// At the left what can be done, at the right what the chosen row is.
type updatePage struct {
	rows   picker
	newer  *Newer
	err    error // the question about a newer release could not be asked
	asking bool
	asks   int

	verifying int    // the run that verifies the release
	whole     string // what the last verify found: "" not yet
	broken    bool
}

type newerMsg struct {
	n     int
	newer Newer
	err   error
}

const (
	rowRelease  = "release"
	rowNewer    = "newer"
	rowVerify   = "verify"
	rowReport   = "report"
	rowLicences = "licences"
)

func (p *updatePage) init(version string) {
	p.rows = newPicker(nil)
	p.refresh(version)
}

// refresh says again what the rows are set to.
func (p *updatePage) refresh(version string) {
	p.rows.set([]choice{{id: rowRelease, name: "This release", value: version, about: "what it is made of, proven on and its notes"},
		{id: rowNewer, name: "Newer release", value: p.newerWord(), quiet: p.newer == nil || p.newer.Version == "", about: "a release published after this one"},
		{id: rowVerify, name: "Verify the release", about: "every file against its sha256, and the signature"},
		{id: rowReport, name: "Make a report for an issue", about: "a text file without names or serial numbers"},
		{id: rowLicences, name: "Licences", about: "of the software hao is made of"}})
}

// ask asks whether there is a newer release.
func (p *updatePage) ask(m *UI) tea.Cmd {
	p.asking, p.err = true, nil
	p.asks++
	p.refresh(m.o.Version)
	n, ctx, t := p.asks, m.ctx, m.o.Tools
	return func() tea.Msg {
		nw, err := t.Newer(ctx)
		return newerMsg{n, nw, err}
	}
}

func (p *updatePage) result(msg newerMsg, version string) {
	if msg.n != p.asks {
		return
	}
	p.asking, p.err, p.newer = false, msg.err, nil
	if msg.err == nil {
		p.newer = &msg.newer
	}
	p.refresh(version)
}

// ended notes what a verify of the release found, when R was it.
func (p *updatePage) ended(r *run) {
	if r == nil || r.id != p.verifying || !r.done {
		return
	}
	switch {
	case r.err == nil:
		p.whole, p.broken = "every file is right", false
	case !r.stopped():
		p.whole, p.broken = sentence(stopOf(r.err).What), true
	}
}

// newerWord is the newer release's row value.
func (p *updatePage) newerWord() string {
	switch {
	case p.asking:
		return "asking"
	case p.err != nil:
		return "could not ask"
	case p.newer == nil:
		return ""
	case p.newer.Version == "":
		return "none"
	}
	return p.newer.Version
}

func (p *updatePage) verb() string {
	switch p.rows.id() {
	case rowRelease:
		return "read about it"
	case rowNewer:
		switch {
		case p.asking:
			return ""
		case p.newer != nil && p.newer.Version != "":
			return "update"
		}
		return "ask again"
	case rowVerify:
		return "verify it"
	case rowReport:
		return "make the report"
	}
	return "read them"
}

func (p *updatePage) keys(*UI) []key.Binding {
	out := []key.Binding{dialog.Key("↑↓", "move", "up", "down")}
	if v := p.verb(); v != "" {
		out = append(out, dialog.Key("enter", v))
	}
	return out
}

func (p *updatePage) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "up", "k":
		p.rows.move(-1)
	case "down", "j":
		p.rows.move(1)
	case "enter":
		return p.act(m)
	}
	return nil
}

func (p *updatePage) act(m *UI) tea.Cmd {
	t := m.o.Tools
	switch p.rows.id() {
	case rowRelease:
		m.dialog.Push(&dialog.Reader{Name: "release", Title: "hao " + m.o.Version, Text: func(s style.Styles, w int) []string {
			return s.Markdown(t.About(), w)
		}})
	case rowNewer:
		if p.asking {
			return nil
		}
		if p.newer != nil && p.newer.Version != "" {
			return m.begin(t.Update(*p.newer), pageUpdate)
		}
		return p.ask(m)
	case rowVerify:
		cmd := m.begin(t.Verify(), pageUpdate)
		if m.run != nil && m.run.page == pageUpdate {
			p.verifying = m.run.id
		}
		return cmd
	case rowReport:
		return m.begin(t.Report(), pageUpdate)
	case rowLicences:
		m.dialog.Push(&dialog.Reader{Name: "licences", Title: "Licences", Text: func(s style.Styles, w int) []string {
			return strings.Split(s.Base.Width(w).Render(t.Licences()), "\n")
		}})
	}
	return nil
}

func (p *updatePage) view(m *UI, h int) []string {
	out, _ := p.draw(m, h)
	return out
}

// draw is the page in H rows, and where its rows can be clicked: the release's facts, the work band (what can be done
// and what the chosen row is; at the right what the release is made of), the next band.
func (p *updatePage) draw(m *UI, h int) ([]string, []hit) {
	s, l := m.look.s, m.lay
	facts, nx := factsBand(s, l, p.tiles(m)), p.next(m)
	bare := 4 + len(p.rows.rows)
	full := bare + 1 + len(p.about(m, l.w-4, false))
	if p.rows.id() == rowRelease { // what it adds there fills the panel; the stack goes before it does not
		full = bare
	}
	_, f, wk, n := bandRows(h, false, len(facts) > 0, nx.there(), workLeast(l, h, nx.there(), bare, full))
	if f == 0 {
		facts = nil
	}
	stride := 0
	left := func(w, h int) []string {
		var rows []string
		rows, stride = p.rows.fitted(s.OnSurface(), w-4, h, !m.inMenu, p.about(m, w-4, facts == nil))
		return s.Panel("This release", "", append([]string{""}, rows...), w, h)
	}
	work, _, _ := workPair(l, wk, bare, full, left, func(w, h int) []string { return p.madeOf(m, w, h) })
	var nb []string
	if n > 0 {
		nb = nx.band(s, l.w)
	}
	y := 0
	if facts != nil {
		y = f + 1
	}
	return column(h, facts, work, nb), pickerHits(&p.rows, 0, y+3, l.left, stride)
}

// next is enter on the chosen row, and what follows it.
func (p *updatePage) next(m *UI) next {
	n := next{does: p.verb()}
	switch p.rows.id() {
	case rowRelease:
		n.then = "proven on, notes and the security statement"
	case rowNewer:
		n.then = "hao asks the releases on GitHub"
		if p.newer != nil && p.newer.Version != "" {
			n.does, n.then = "update to "+p.newer.Version, "this release stays until the new one is checked"
		}
	case rowVerify:
		n.then = "every file against its sha256; nothing is changed"
	case rowReport:
		n.then = "a text file for an issue, without names or serial numbers"
	case rowLicences:
		n.then = "of the software hao is made of"
	}
	return n
}

// tiles are the release's single facts: which it is and whether it is signed, whether it is whole, and the newer one.
func (p *updatePage) tiles(m *UI) []tile {
	on := surface(&m.look).s
	release := tile{"Release", m.o.Version, "not signed", on.Mark(engine.Warn)}
	if m.o.Tools.Signed() {
		release = tile{"Release", m.o.Version, "signed", on.Mark(engine.OK)}
	}
	whole := tile{"Whole", "not checked yet", "verify it below", ""}
	if p.whole != "" {
		whole = tile{"Whole", "checked", p.whole, on.Mark(engine.OK)}
		if p.broken {
			whole.mark = on.Mark(engine.Fail)
		}
	}
	newer := tile{"Newer release", "none", "this is the newest", on.Mark(engine.OK)}
	switch {
	case p.asking:
		newer = tile{"Newer release", "asking", "", ""}
	case p.err != nil:
		newer = tile{"Newer release", "not known", "could not ask", on.Mark(engine.Fail)}
	case p.newer != nil && p.newer.Version != "":
		newer = tile{"Newer release", p.newer.Version, "ready to update", on.Mark(engine.Warn)}
	}
	return []tile{release, whole, newer}
}

// about is what the chosen row is, W wide, under the rows in their panel. FACTS adds what the tiles say when they are not
// there.
func (p *updatePage) about(m *UI, w int, facts bool) []string {
	on, t := surface(&m.look), m.o.Tools
	in := min(w, prose)
	switch p.rows.id() {
	case rowRelease:
		// what the release says of itself beyond the four sources, which are with the stack
		var more []engine.Row
		for _, r := range t.Release() {
			if !slices.ContainsFunc(engine.OriginNames[:], func(n string) bool { return strings.EqualFold(n, r.Label) }) && r.Label != "Release" {
				more = append(more, r)
			}
		}
		if facts {
			signed, whole := "no: hao could not check who made it", "not checked yet"
			if t.Signed() {
				signed = "yes, and the signature is right"
			}
			if p.whole != "" {
				whole = p.whole
			}
			more = append(more, engine.Row{Label: "Signed", Value: signed}, engine.Row{Label: "Whole", Value: whole})
		}
		return rows(on.s, more, in)
	case rowNewer:
		switch {
		case p.asking:
			return []string{m.spin.View() + on.s.Base.Render(" Asking whether there is one")}
		case p.err != nil:
			st := stopOf(p.err)
			return append([]string{on.s.Error.Render(on.s.Glyphs.Cross + " Could not ask")},
				words(sentence(cmp.Or(st.Why, st.What))+". Check the network, then ask again.", in, on.s.Base)...)
		case p.newer == nil || p.newer.Version == "":
			return []string{on.s.Mark(engine.OK) + on.s.Base.Render(" "+m.o.Version+" is the newest")}
		}
		n := p.newer
		out := []engine.Row{{Label: "Release", Value: n.Version}}
		if n.Size > 0 {
			out = append(out, engine.Row{Label: "Download", Value: engine.HumanSize(n.Size)})
		}
		lines := rows(on.s, out, in)
		if n.Notes != "" {
			lines = append(append(lines, ""), on.s.Markdown(n.Notes, in)...)
		}
		return lines
	case rowVerify:
		lines := words("Nothing is changed. A file that differs is named, with what to do.", in, on.s.Base)
		if p.whole != "" {
			mark := on.s.Mark(engine.OK)
			if p.broken {
				mark = on.s.Mark(engine.Fail)
			}
			lines = append(lines, "", mark+on.s.Base.Render(" "+sentence(p.whole)))
		}
		return lines
	case rowReport:
		return words("Attach it to an issue on GitHub. It says what this Mac is, what hao did and what went wrong.", in, on.s.Base)
	}
	return words("Each with the software it covers and where its source is.", in, on.s.Base)
}

// madeOf is the work band's right panel, W by H: what the release is made of. The image it makes, as the stack draws
// it for the Mac hao is set up for, and under it the four sources with their versions.
func (p *updatePage) madeOf(m *UI, w, h int) []string {
	var foot []string
	if rows := sourceRows(m, surface(&m.look), w-4); len(rows) > 0 {
		foot = append([]string{""}, rows...)
	}
	return imagePanel(m, m.shownMac(), foot, w, h)
}

// sourceRows are the four sources, a row each: its colour, its name and its version as the release says it. None when
// the release names no version: the stack's own legend has the names.
func sourceRows(m *UI, on *look, w int) []string {
	versions := map[string]string{}
	for _, r := range m.o.Tools.Release() {
		versions[r.Label] = strings.TrimPrefix(r.Value, "macOS ")
	}
	names := engine.OriginNames[:len(on.theme.Origins)]
	nameW := 0
	for _, n := range names {
		nameW = max(nameW, ansi.StringWidth(n))
	}
	var out []string
	known := false
	for i, n := range names {
		known = known || versions[sentence(n)] != ""
		row := strings.Repeat(" ", railW) + ink(on, on.theme.Origins[i]).Render(on.s.Glyphs.Swatch) + " " + on.s.Title.Render(cell(on.s.Glyphs, sentence(n), nameW, false))
		if v := versions[sentence(n)]; v != "" && railW+2+nameW+2+ansi.StringWidth(v) <= w {
			row += "  " + on.s.Muted.Render(v)
		}
		out = append(out, row)
	}
	if !known {
		return nil
	}
	return out
}
