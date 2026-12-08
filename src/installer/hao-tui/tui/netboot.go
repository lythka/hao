package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// netbootPage installs over a cable: this Mac serves the installer and the MacBook Pro starts from it. At the left what is
// installed, at the right the cable and the steps.
type netbootPage struct {
	cables  []engine.Link
	loading bool
	reads   int
	err     error
	rows    picker // the installation files, then the images that fit
	moved   bool   // the person chose: what hao chose first does not come back
}

type cablesMsg struct {
	n      int
	cables []engine.Link
	err    error
}

func (p *netbootPage) read(m *UI) tea.Cmd {
	p.loading = true
	p.reads++
	n, ctx, nb := p.reads, m.ctx, m.o.NetBoot
	return func() tea.Msg {
		c, err := nb.Cables(ctx)
		return cablesMsg{n, c, err}
	}
}

func (p *netbootPage) result(msg cablesMsg) {
	if msg.n == p.reads {
		p.loading, p.cables, p.err = false, msg.cables, msg.err
	}
}

// live is the wired port with a cable in it, or nil.
func (p *netbootPage) live() *engine.Link {
	for i := range p.cables {
		if p.cables[i].Active {
			return &p.cables[i]
		}
	}
	return nil
}

// offers are the images NetBoot can serve; nil is the installation files.
func (p *netbootPage) offers(m *UI) []*engine.Image {
	out := []*engine.Image{nil}
	for i := range m.images.all {
		if im := &m.images.all[i]; im.Present && (im.Model == "" || im.Model == netbootMac) {
			out = append(out, im)
		}
	}
	return out
}

// netbootMac is the only Mac NetBoot has been made for.
const netbootMac = "MacBookPro9,2"

const filesRow = "files"

// preselect lists what can be installed again, and chooses the first image for the Mac hao is set up for until the person
// chooses.
func (p *netbootPage) preselect(m *UI) {
	rows := []choice{{id: filesRow, name: "The installation files", value: "built there", quiet: true}}
	first := ""
	for _, im := range p.offers(m)[1:] {
		rows = append(rows, choice{id: im.Path, name: im.Name, value: engine.HumanSize(im.Bytes), quiet: true})
		if first == "" && im.Model == m.o.For {
			first = im.Path
		}
	}
	p.rows.set(rows)
	if !p.moved && first != "" {
		p.rows.to(first)
	}
}

// offer is what is chosen: nil is the installation files.
func (p *netbootPage) offer(m *UI) *engine.Image {
	for _, im := range p.offers(m)[1:] {
		if im.Path == p.rows.id() {
			return im
		}
	}
	return nil
}

func (p *netbootPage) ready() bool { return p.live() != nil && !p.loading }

func (p *netbootPage) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "r":
		return p.read(m)
	case "up", "k":
		p.rows.move(-1)
		p.moved = true
	case "down", "j":
		p.rows.move(1)
		p.moved = true
	case "enter":
		if c := p.live(); c != nil && !p.loading {
			return m.begin(m.o.NetBoot.Serve(*c, p.offer(m)), pageNetBoot)
		}
	}
	return nil
}

func (p *netbootPage) keys(*UI) []key.Binding {
	out := []key.Binding{dialog.Key("↑↓", "move", "up", "down")}
	if p.ready() {
		out = append(out, dialog.Key("enter", "start NetBoot"))
	}
	return append(out, dialog.Key("r", "look for the cable again"))
}

func (p *netbootPage) view(m *UI, h int) []string {
	out, _ := p.draw(m, h)
	return out
}

// draw is the page in H rows, and where its rows can be clicked.
func (p *netbootPage) draw(m *UI, h int) ([]string, []hit) {
	s, lay, on := m.look.s, m.lay, surface(&m.look)
	cable, state, how := "None found", engine.Fail, "connect the two Macs, then press r"
	switch c := p.live(); {
	case p.loading && len(p.cables) == 0:
		cable, state, how = "Looking", engine.Waiting, "for a cable"
	case p.err != nil:
		cable, how = "Not known", "the network ports could not be read: press r"
	case c != nil:
		cable, state, how = c.Port, engine.OK, "connected"
	}
	title, note := s.Title.Render("Install over an Ethernet cable"), s.Muted.Render("for "+netbootMac+"   ")+s.Mark(engine.Warn)+s.Base.Render(" not tested on hardware yet")
	head := []string{title + "   " + note, ""}
	if ansi.StringWidth(head[0]) > lay.w { // the note goes under the title, in place of the blank row
		head = []string{title, note}
	}
	w := lay.left
	if lay.right == 0 {
		w = lay.w
	}
	list := s.Panel("What it installs", "", p.rows.view(on.s, w-4, len(p.rows.rows), !m.inMenu), w, 0)
	hits := pickerHits(&p.rows, 0, len(head)+2, w)
	aw := lay.about()
	right := s.Panel("", "", []string{on.s.Muted.Render("Cable   ") + on.s.Mark(state) + on.s.Base.Render(" "+cable) + on.s.Muted.Render("  "+how)}, aw, 0)
	if m.o.For != "" && m.o.For != netbootMac {
		right = append(right, "", s.Mark(engine.Warn)+s.Base.Render(" NetBoot is made for "+netbootMac+" only, not "+m.o.For))
	}
	right = append(append(right, ""), s.Panel("", "", steps(on, []string{"Connect the two Macs with an Ethernet cable", "Press enter here and give your password",
		"Restart the MacBook Pro and hold N until a globe appears", "Compare the six digits on both Macs", "Choose the disk on the MacBook Pro"}, min(aw-4, prose)), aw, 0)...)
	if p.ready() {
		right = append(right, "", s.Action.Render(" enter ")+s.Title.Render("  Start NetBoot"))
	}
	return append(head, beside(lay, list, right, h-len(head))...), hits
}
