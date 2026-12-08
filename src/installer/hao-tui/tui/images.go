package tui

import (
	"cmp"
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
			Text:  []string{"The image (" + engine.HumanSize(im.Bytes) + ") is removed from this Mac. Installers made from it keep working."},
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
		Text: []string{"An image is a finished macOS 27 system. An installer or NetBoot that carries one installs faster."},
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
	out := []key.Binding{dialog.Key("n", "build an image"), dialog.Key("r", "look again")}
	if im := p.current(); im != nil {
		out = []key.Binding{dialog.Key("enter", "use on an installer"), dialog.Key("n", "build"), dialog.Key("v", "verify"), dialog.Key("d", "delete")}
	}
	return out
}

func (p *imagesPage) view(m *UI, h int) []string {
	s, lay := m.look.s, m.lay
	out := []string{s.Title.Render("Images")}
	for _, t := range wrap("Finished macOS 27 systems, ready for an installer or NetBoot.", min(lay.left, prose)) {
		out = append(out, s.Muted.Render(t))
	}
	out = append(out, "")
	switch {
	case p.loading && len(p.all) == 0:
		return append(out, m.spin.View()+s.Base.Render(" Looking for images"))
	case p.err != nil:
		out = append(out, s.Error.Render(s.Glyphs.Cross+" The images could not be read"))
		for _, t := range wrap(sentence(stopOf(p.err).Why), min(lay.left, prose)) {
			out = append(out, s.Base.Render(t))
		}
		return out
	case len(p.all) == 0:
		return append(out, s.Base.Render("There are none yet. Press n to build one."), s.Muted.Render("You do not need one to make an installer."))
	}
	l := p.l
	l.SetDelegate(imageRow{s})
	l.SetSize(lay.left, min(len(p.all)*optionRows, max(optionRows, h-len(out)-10)))
	out = append(out, strings.Split(l.View(), "\n")...)
	im := p.current()
	if im == nil {
		return out
	}
	on := s.OnSurface()
	checked := "not checked yet"
	if v := im.Verified; v != nil && v.OK {
		checked = "every part was right on " + v.At.Format("2006-01-02")
	} else if v != nil {
		checked = "damaged: " + v.Text
	}
	facts := []engine.Row{{Label: "For", Value: im.Model}, {Label: "Where", Value: im.Path}, {Label: "Checked", Value: checked}}
	if im.Release != "" {
		facts = append(facts, engine.Row{Label: "Release", Value: im.Release})
	}
	w := cmp.Or(lay.right, min(lay.w, prose))
	about := s.Panel(im.Name, "", append([]string{""}, rows(on, facts, w-4)...), w, 0)
	if lay.right == 0 {
		return append(append(out, ""), about...)
	}
	return beside(lay, out, about)
}

type imageRow struct{ s style.Styles }

func (imageRow) Height() int                         { return optionRows }
func (imageRow) Spacing() int                        { return 0 }
func (imageRow) Update(tea.Msg, *list.Model) tea.Cmd { return nil }

func (r imageRow) Render(w io.Writer, l list.Model, i int, it list.Item) {
	s, im := r.s, it.(imageItem)
	name, mark := s.Base, " "
	if i == l.Index() {
		name, mark = s.Title, s.Focus.Render(s.Glyphs.Focus)
	}
	note := engine.HumanSize(im.Bytes)
	if !im.Present {
		note = "Not there: connect the drive it is on"
	}
	fmt.Fprint(w, mark+" "+name.Render(s.Glyphs.Truncate(im.Name, l.Width()-2))+"\n  "+s.Muted.Render(s.Glyphs.Truncate(note, l.Width()-2))+"\n")
}
