package tui

import (
	"fmt"
	"io"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// imagesPage lists the finished macOS 27 systems on this Mac and its drives.
type imagesPage struct {
	l       list.Model
	all     []engine.Image
	loading bool
	reads   int
	err     error
}

type imagesMsg struct {
	n      int
	images []engine.Image
	err    error
}

type imageItem struct{ engine.Image }

// FilterValue implements list.Item.
func (i imageItem) FilterValue() string { return i.Name }

func (p *imagesPage) read(m *UI) tea.Cmd {
	p.loading = true
	p.reads++
	n, ctx, im := p.reads, m.ctx, m.o.Images
	return func() tea.Msg {
		all, err := im.List(ctx)
		return imagesMsg{n, all, err}
	}
}

func (p *imagesPage) result(msg imagesMsg) {
	if msg.n != p.reads {
		return
	}
	at := p.l.Index()
	p.loading, p.all, p.err = false, msg.images, msg.err
	rows := make([]list.Item, len(p.all))
	for i, im := range p.all {
		rows[i] = imageItem{im}
	}
	p.l = list.New(rows, imageRow{}, 80, 10)
	p.l.SetShowTitle(false)
	p.l.SetShowHelp(false)
	p.l.SetShowStatusBar(false)
	p.l.SetShowPagination(false)
	p.l.SetFilteringEnabled(false)
	p.l.DisableQuitKeybindings()
	p.l.Select(max(0, min(at, len(rows)-1)))
}

func (p *imagesPage) current() *engine.Image {
	if it, ok := p.l.SelectedItem().(imageItem); ok {
		return &it.Image
	}
	return nil
}

func (p *imagesPage) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	im := p.current()
	switch k.String() {
	case "n":
		if p.loading && len(p.all) == 0 {
			return nil
		}
		p.askName(m)
		return nil
	case "r":
		return p.read(m)
	}
	if im == nil {
		return nil
	}
	switch k.String() {
	case "enter", "v", "d":
		if !im.Present {
			m.notice = im.Name + " is not there. Connect the drive it is on, then press r."
			return nil
		}
	}
	switch k.String() {
	case "enter":
		if m.run.running() {
			return m.begin(Task{}, pageMake)
		}
		if m.run != nil && m.run.page == pageMake {
			m.run = nil // an ended job would hide the question
		}
		m.make.c.Image = im
		m.make.stage = stageMac
		m.notice = "The installer will carry " + im.Name
		return m.open(pageMake)
	case "v":
		return m.begin(m.o.Images.Verify(*im), pageImages)
	case "d":
		name := im.Name
		m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: "delete", Title: "Delete " + name + "?", Danger: true,
			Text:  []string{engine.HumanSize(im.Bytes) + ". Installers made from it keep working."},
			Label: "Type its name to delete it", Verb: "delete the image",
			Problem: func(v string) string {
				if strings.TrimSpace(v) != name {
					return "That is not its name. Type " + name
				}
				return ""
			}}, "", ""))
		return nil
	}
	p.l, _ = p.l.Update(k)
	return nil
}

func (p *imagesPage) askName(m *UI) {
	have := p.all
	m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: "build", Title: "Build an image", Label: "Its name", Verb: "build the image",
		Problem: func(v string) string {
			if why := engine.ImageNameProblem(v); why != "" {
				return sentence(why)
			}
			for _, im := range have {
				if strings.EqualFold(im.Name, v) {
					return "There is an image with that name already"
				}
			}
			return ""
		}}, m.o.Images.Suggest(have), ""))
}

func (p *imagesPage) keys() []key.Binding {
	if p.current() == nil {
		return []key.Binding{dialog.Key("n", "new image"), dialog.Key("r", "look again")}
	}
	return []key.Binding{dialog.Key("↑↓", "choose", "up", "down"), dialog.Key("enter", "put on an installer"), dialog.Key("n", "new"), dialog.Key("v", "verify"), dialog.Key("d", "delete")}
}

func (p *imagesPage) view(m *UI, h int) []string {
	s, lay, on := m.look.s, m.lay, surface(&m.look)
	w := lay.left
	panel := func(lines ...string) []string {
		return s.Panel("Images", "", append([]string{""}, lines...), w, 0)
	}
	switch {
	case p.loading && len(p.all) == 0:
		return panel(m.spin.View() + on.s.Base.Render(" Looking for images"))
	case p.err != nil:
		lines := []string{on.s.Error.Render(s.Glyphs.Cross + " The images could not be read")}
		for _, t := range wrap(sentence(stopOf(p.err).Why), min(w-4, prose)) {
			lines = append(lines, on.s.Base.Render(t))
		}
		return panel(lines...)
	case len(p.all) == 0:
		return panel(on.s.Base.Render("None yet. An image is macOS 27 already put together for one Mac."), "", on.s.Action.Render(" n ")+on.s.Title.Render("  Build an image"))
	}
	im := p.current()
	if im == nil {
		return nil
	}
	checked := "not yet"
	if v := im.Verified; v != nil && v.OK {
		checked = v.At.Format("2006-01-02") + ", every part is right"
	} else if v != nil {
		checked = "damaged: " + v.Text
	}
	facts := []engine.Row{{Label: "For", Value: im.Model}, {Label: "Size", Value: engine.HumanSize(im.Bytes)}, {Label: "Where", Value: im.Path}, {Label: "Checked", Value: checked}}
	if im.Release != "" {
		facts = append(facts, engine.Row{Label: "Release", Value: im.Release})
	}
	aw := lay.about()
	about := s.Panel(im.Name, "", append([]string{""}, rows(on.s, facts, aw-4)...), aw, 0)
	room := max(len(about), min(h, len(p.all)+4)) // both end on the same row
	if lay.right == 0 {
		room = min(h-len(about)-1, len(p.all)+4)
	}
	l := p.l
	l.SetDelegate(imageRow{on.s})
	l.SetSize(w-4, max(1, room-4))
	list := s.Panel("Images", fmt.Sprint(len(p.all)), append([]string{""}, strings.Split(l.View(), "\n")...), w, room)
	return beside(lay, list, about, h)
}

type imageRow struct{ s style.Styles }

func (imageRow) Height() int                         { return 1 }
func (imageRow) Spacing() int                        { return 0 }
func (imageRow) Update(tea.Msg, *list.Model) tea.Cmd { return nil }

func (r imageRow) Render(w io.Writer, l list.Model, i int, it list.Item) {
	s, im := r.s, it.(imageItem)
	name, mark := s.Base, " "
	if i == l.Index() {
		name, mark = s.Title, s.Focus.Render(s.Glyphs.Focus)
	}
	note, size := s.Muted, engine.HumanSize(im.Bytes)
	if !im.Present {
		note, size = s.Warning, "not connected"
	}
	const last = 14
	fmt.Fprint(w, mark+" "+name.Render(cell(s.Glyphs, im.Name, l.Width()-2-last, false))+note.Render(cell(s.Glyphs, size, last, true)))
}
