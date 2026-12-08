package tui

import (
	"cmp"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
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

func (p *netbootPage) view(m *UI) []string {
	s, lay := m.look.s, m.lay
	w := min(lay.left, prose)
	out := []string{s.Title.Render("NetBoot")}
	for _, t := range wrap("Install over an Ethernet cable, without a USB drive. Only for "+netbootMac+".", w) {
		out = append(out, s.Muted.Render(t))
	}
	cable := ""
	switch c := p.live(); {
	case p.loading && len(p.cables) == 0:
		cable = m.spin.View() + " Looking for a cable"
	case p.err != nil:
		cable = s.Glyphs.Cross + " The network ports could not be read. Press r."
	case c == nil:
		cable = s.Glyphs.Warn + " None found. Connect the two Macs, then press r."
	default:
		cable = s.Glyphs.Check + " " + c.Port
	}
	what := "the installation files: macOS 27 is made on the MacBook Pro"
	if im := p.offer(m); im != nil {
		what = im.Name
	}
	out = append(append(out, ""), rows(s, []engine.Row{{Label: "Cable", Value: cable}, {Label: "Installs", Value: what}}, w)...)
	if p.live() != nil && !p.loading {
		out = append(out, "", s.Action.Render(" enter ")+s.Title.Render("  Start NetBoot"))
	}
	on := m.look
	on.s = s.OnSurface()
	pw := cmp.Or(lay.right, w)
	how := s.Panel("How it goes", "", append([]string{""}, steps(&on, []string{"Connect this Mac and the MacBook Pro with an Ethernet cable.", "Start NetBoot here. hao asks for your password.",
		"Turn the MacBook Pro on and hold the N key until a globe appears.", "Both Macs show six digits. Compare them and answer here.",
		"Choose the disk to erase on the MacBook Pro."}, pw-4)...), pw, 0)
	if lay.right == 0 {
		return append(append(out, ""), how...)
	}
	return beside(lay, out, how)
}
