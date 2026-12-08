package tui

import (
	"cmp"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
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
	p.rows.set([]choice{{id: rowRelease, name: "This release", value: version}, {id: rowNewer, name: "Newer release", value: p.newerWord(),
		quiet: p.newer == nil || p.newer.Version == ""}, {id: rowVerify, name: "Verify the release"},
		{id: rowReport, name: "Make a report for an issue"}, {id: rowLicences, name: "Licences"}})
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

// draw is the page in H rows, and where its rows can be clicked: the release's facts as tiles where there is room, then
// what can be done and what the chosen row is, two filled panels on the page's grid that reach its last row.
func (p *updatePage) draw(m *UI, h int) ([]string, []hit) {
	s, lay := m.look.s, m.lay
	var head []string
	if tiles := tileRows(s, p.tiles(m), lay.w, 22); len(tiles) > 0 && h-len(tiles)-1 >= 7+1+6 {
		head = append(tiles, "")
	}
	list := func(w, h int) []string {
		return s.Panel("", "", p.rows.view(s.OnSurface(), w-4, len(p.rows.rows), !m.inMenu), w, h)
	}
	out, _, _ := pair(lay, h-len(head), list, func(w, h int) []string { return p.about(m, w, h, head == nil) })
	return append(head, out...), pickerHits(&p.rows, 0, len(head)+1, min(lay.w, max(lay.left, 1)))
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

// about is what the chosen row is, W by H. FACTS adds what the tiles say when they are not there.
func (p *updatePage) about(m *UI, w, h int, facts bool) []string {
	s, on, t := m.look.s, surface(&m.look), m.o.Tools
	in := min(w-4, prose)
	panel := func(title, meta string, lines ...string) []string {
		return s.Panel(title, meta, append([]string{""}, lines...), w, h)
	}
	switch p.rows.id() {
	case rowRelease:
		signed, whole := "no: hao could not check who made it", "not checked yet"
		if t.Signed() {
			signed = "yes, and the signature is right"
		}
		if p.whole != "" {
			whole = p.whole
		}
		var lines []string
		if facts {
			lines = append(rows(on.s, []engine.Row{{Label: "Signed", Value: signed}, {Label: "Whole", Value: whole}}, in), "")
		}
		if p.broken {
			lines = append(lines, on.s.Error.Render(on.s.Glyphs.Cross+" ")+on.s.Base.Render("Download hao again"), "")
		}
		return panel("hao "+m.o.Version, "", append(lines, madeOf(m, on, in)...)...)
	case rowNewer:
		switch {
		case p.asking:
			return panel("Newer release", "", m.spin.View()+on.s.Base.Render(" Asking whether there is one"))
		case p.err != nil:
			st := stopOf(p.err)
			return panel("Newer release", "", append([]string{on.s.Error.Render(on.s.Glyphs.Cross + " Could not ask")},
				words(sentence(cmp.Or(st.Why, st.What))+". Check the network, then ask again.", in, on.s.Base)...)...)
		case p.newer == nil || p.newer.Version == "":
			return panel("Newer release", "", on.s.Mark(engine.OK)+on.s.Base.Render(" "+m.o.Version+" is the newest"))
		}
		n := p.newer
		lines := rows(on.s, []engine.Row{{Label: "Release", Value: n.Version}, {Label: "Download", Value: engine.HumanSize(n.Size)}}, in)
		if n.Notes != "" {
			lines = append(append(lines, ""), on.s.Markdown(n.Notes, in)...)
		}
		return panel("Newer release", n.Version, lines...)
	case rowVerify:
		lines := words("Reads every file of the release and compares it with its sha256, and checks the signature. Nothing is changed.", in, on.s.Base)
		if p.whole != "" {
			mark := on.s.Mark(engine.OK)
			if p.broken {
				mark = on.s.Mark(engine.Fail)
			}
			lines = append(lines, "", mark+on.s.Base.Render(" "+sentence(p.whole)))
		}
		return panel("Verify the release", "", lines...)
	case rowReport:
		return panel("Make a report for an issue", "", words("A text file to attach to an issue on GitHub: what this Mac is, what hao did and what went wrong. Names and serial numbers are left out.", in, on.s.Base)...)
	}
	return panel("Licences", "", words("The licences of the software hao is made of.", in, on.s.Base)...)
}

// madeOf is what the release is made of.
//
// The stack's place: this is to be the stack of layers, with the same layer and source names as the Make page (the stack's
// owner provides it at the merge). Until then it is the release's own rows.
func madeOf(m *UI, on *look, w int) []string {
	return rows(on.s, m.o.Tools.Release(), w)
}
