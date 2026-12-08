package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// netbootPage installs over a cable: this Mac serves the installer and the MacBook Pro starts from it.
type netbootPage struct {
	cables  []engine.Link
	loading bool
	reads   int
	err     error
	image   int // which image is offered: 0 is the installation files, then the images that fit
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

func (p *netbootPage) offer(m *UI) *engine.Image {
	all := p.offers(m)
	return all[p.image%len(all)]
}

func (p *netbootPage) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "r":
		return p.read(m)
	case "i":
		p.image = (p.image + 1) % len(p.offers(m))
	case "enter":
		if c := p.live(); c != nil && !p.loading {
			return m.begin(m.o.NetBoot.Serve(*c, p.offer(m)), pageNetBoot)
		}
	}
	return nil
}

func (p *netbootPage) keys(m *UI) []key.Binding {
	var out []key.Binding
	if p.live() != nil && !p.loading {
		out = append(out, dialog.Key("enter", "start NetBoot"))
	}
	if len(p.offers(m)) > 1 {
		out = append(out, dialog.Key("i", "other image"))
	}
	return append(out, dialog.Key("r", "look again"))
}

func (p *netbootPage) view(m *UI, h int) []string {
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
	what, note := "The installation files", "macOS is put together on the MacBook Pro"
	if im := p.offer(m); im != nil {
		what, note = im.Name, engine.HumanSize(im.Bytes)
	}
	head := []string{s.Title.Render("Install over an Ethernet cable") + s.Muted.Render("   "+netbootMac+"   ") + s.Warning.Render("not tested on hardware yet"), ""}
	var facts []string
	if lay.w >= pairFrom {
		ws := style.Ratio(lay.w, gutter, 1, 1)
		facts = s.Columns(gutter, ws, s.Tile("Cable", cable, how, on.s.Mark(state), ws[0]), s.Tile("Installs", what, note, "", ws[1]))
	} else {
		facts = s.Panel("", "", style.Grid([][]string{{"Cable", on.s.Mark(state) + " " + cable + on.s.Muted.Render("  "+how)}, {"Installs", what + on.s.Muted.Render("  "+note)}}, lay.w-4, on.s.Muted.PaddingRight(3), on.s.Base), lay.w, 0)
	}
	steps := s.Panel("", "", steps(on, []string{"Connect the two Macs with an Ethernet cable", "Press enter here and give your password",
		"Restart the MacBook Pro and hold N until a globe appears", "Compare the six digits on both Macs", "Choose the disk on the MacBook Pro"}, min(lay.w-4, prose)), lay.w, 0)
	out := append(append(append(head, facts...), ""), steps...)
	if p.live() != nil && !p.loading && len(out)+2 <= h {
		out = append(out, "", s.Action.Render(" enter ")+s.Title.Render("  Start NetBoot"))
	}
	return out
}
