package tui

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
)

// imagesPage lists the finished macOS 27 systems on this Mac and its drives. At the left the images and a row for a new one;
// at the right the chosen image and what can be done with it, which enter or the right arrow opens.
type imagesPage struct {
	l        list.Model
	acts     picker
	right    bool // the keys are in the image's actions
	all      []engine.Image
	loading  bool
	read1    bool // the list was read once: the cursor stays where the person put it
	reads    int
	err      error
	buildFor engine.Choice // the Mac the image being named is for
}

// newImage is the last row of the list.
const newImage = "New image"

type imagesMsg struct {
	n      int
	images []engine.Image
	err    error
}

// imageItem is a row: an image, or the row that builds a new one.
type imageItem struct {
	engine.Image
	new bool
}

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

func (p *imagesPage) result(m *UI, msg imagesMsg) {
	if msg.n != p.reads {
		return
	}
	at := p.l.Index()
	p.loading, p.all, p.err = false, msg.images, msg.err
	rows := make([]list.Item, 0, len(p.all)+1)
	for _, im := range p.all {
		rows = append(rows, imageItem{Image: im})
	}
	rows = append(rows, imageItem{Image: engine.Image{ImageRec: engine.ImageRec{Name: newImage}}, new: true})
	p.l = list.New(rows, imageRow{}, 80, 10)
	p.l.SetShowTitle(false)
	p.l.SetShowHelp(false)
	p.l.SetShowStatusBar(false)
	p.l.SetShowPagination(false)
	p.l.SetFilteringEnabled(false)
	p.l.DisableQuitKeybindings()
	if !p.read1 { // the first time, the first image for the Mac hao is set up for
		at = 0
		for i, im := range p.all {
			if im.Model != "" && im.Model == m.o.For {
				at = i
				break
			}
		}
	}
	p.read1 = true
	p.l.Select(max(0, min(at, len(rows)-1)))
	p.acts = newPicker([]choice{{id: "put", name: "Put on an installer"}, {id: "verify", name: "Verify"}, {id: "delete", name: "Delete"}})
	if p.current() == nil {
		p.right = false
	}
}

// current is the chosen image, or nil on the row for a new one.
func (p *imagesPage) current() *engine.Image {
	if it, ok := p.l.SelectedItem().(imageItem); ok && !it.new {
		return &it.Image
	}
	return nil
}

// toNew puts the cursor on the row for a new image.
func (p *imagesPage) toNew() {
	p.right = false
	if n := len(p.l.Items()); n > 0 {
		p.l.Select(n - 1)
	}
}

// cross goes to the actions, or back to the list. It reports false when it is there already, or there is none.
func (p *imagesPage) cross(fwd bool) bool {
	if fwd == p.right || fwd && p.current() == nil {
		return false
	}
	p.right = fwd
	return true
}

func (p *imagesPage) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "n":
		p.startNew(m)
		return nil
	case "r":
		return p.read(m)
	case "d":
		if im := p.current(); im != nil {
			return p.do(m, "delete")
		}
	}
	if p.right {
		switch k.String() {
		case "up", "k":
			p.acts.move(-1)
		case "down", "j":
			p.acts.move(1)
		case "enter":
			return p.do(m, p.acts.id())
		case "esc", "left":
			p.right = false
		}
		return nil
	}
	switch k.String() {
	case "up", "k":
		p.l.Select(max(0, p.l.Index()-1))
	case "down", "j":
		p.l.Select(min(len(p.l.Items())-1, p.l.Index()+1))
	case "enter", "right":
		if p.current() == nil {
			if k.String() == "enter" {
				p.startNew(m)
			}
			return nil
		}
		p.right = true
		p.acts.to("put")
	}
	return nil
}

// do is the action ID on the chosen image.
func (p *imagesPage) do(m *UI, id string) tea.Cmd {
	im := p.current()
	if im == nil {
		return nil
	}
	if !im.Present {
		m.notice = im.Name + " is not there. Connect the drive it is on, then press r."
		return nil
	}
	switch id {
	case "put":
		if m.run.running() {
			return m.begin(Task{}, pageMake)
		}
		if m.run != nil && m.run.page == pageMake {
			m.run = nil // an ended job would hide the question
		}
		m.make.c.Image = im
		m.make.stage = stageMac
		p.right = false
		m.notice = "The installer will carry " + im.Name
		return m.open(pageMake)
	case "verify":
		return m.begin(m.o.Images.Verify(*im), pageImages)
	case "delete":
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
	}
	return nil
}

// startNew asks which Mac the new image is for, the Mac hao is set up for first.
func (p *imagesPage) startNew(m *UI) {
	var items []dialog.Item
	at := ""
	for i, c := range m.make.macs {
		if c.Kind == "other" {
			continue
		}
		name, id, _ := strings.Cut(c.Label, " · ")
		items = append(items, dialog.Item{ID: strconv.Itoa(i), Title: name, Hint: id})
		if c.Model == m.o.For || at == "" {
			at = strconv.Itoa(i)
		}
	}
	m.dialog.Push(dialog.NewList("build-mac", "Which Mac is the image for?", "choose it", items, at, false))
}

// askName asks for the new image's name.
func (p *imagesPage) askName(m *UI, mac engine.Choice) {
	have := p.all
	p.buildFor = mac
	m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: "build", Title: "Build an image for " + mac.Model, Label: "Its name", Verb: "build the image",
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
		}}, m.o.Images.Suggest(have, mac), ""))
}

// pick is a click on the row ID: it chooses it, and a second click is enter.
func (p *imagesPage) pick(m *UI, id string) tea.Cmd {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	if act, ok := strings.CutPrefix(id, "act:"); ok {
		if p.right && p.acts.id() == act {
			return p.key(m, enter)
		}
		p.right = true
		p.acts.to(act)
		return nil
	}
	i, _ := strconv.Atoi(id)
	if !p.right && p.l.Index() == i {
		return p.key(m, enter)
	}
	p.right = false
	p.l.Select(i)
	return nil
}

func (p *imagesPage) keys() []key.Binding {
	move := dialog.Key("↑↓", "move", "up", "down")
	out := []key.Binding{move}
	switch {
	case p.right:
		out = append(out, dialog.Key("enter", strings.ToLower(p.acts.rows[p.acts.l.Index()].name)), dialog.Key("esc", "back"))
	case p.current() != nil:
		out = append(out, dialog.Key("enter", "open"))
	default:
		out = append(out, dialog.Key("enter", "build an image"))
	}
	return append(out, dialog.Key("n", "new image"), dialog.Key("d", "delete the chosen image"), dialog.Key("r", "look again"))
}

func (p *imagesPage) view(m *UI, h int) []string {
	out, _ := p.draw(m, h)
	return out
}

// draw is the page in H rows, and where its rows can be clicked.
func (p *imagesPage) draw(m *UI, h int) ([]string, []hit) {
	s, lay, on := m.look.s, m.lay, surface(&m.look)
	w := lay.left
	panel := func(lines ...string) []string {
		return s.Panel("Images", "", append([]string{""}, lines...), w, 0)
	}
	switch {
	case p.loading && len(p.all) == 0 && p.l.Items() == nil:
		return panel(m.spin.View() + on.s.Base.Render(" Looking for images")), nil
	case p.err != nil:
		lines := []string{on.s.Error.Render(s.Glyphs.Cross + " The images could not be read")}
		for _, t := range wrap(sentence(stopOf(p.err).Why), min(w-4, prose)) {
			lines = append(lines, on.s.Base.Render(t))
		}
		return panel(lines...), nil
	}
	aw := lay.about()
	var about []string
	acts := 0 // the actions' first row in ABOUT
	if im := p.current(); im != nil {
		checked := "not yet"
		if v := im.Verified; v != nil && v.OK {
			checked = v.At.Format("2006-01-02") + ", every part is right"
		} else if v != nil {
			checked = "damaged: " + v.Text
		}
		facts := []engine.Row{{Label: "For", Value: im.Model}, {Label: "Size", Value: engine.HumanSize(im.Bytes)}, {Label: "Where", Value: im.Path}, {Label: "Checked", Value: checked}}
		if !im.Present {
			facts[1].Value = "not connected"
		}
		if im.Release != "" {
			facts = append(facts, engine.Row{Label: "Release", Value: im.Release})
		}
		lines := append(append([]string{""}, rows(on.s, facts, aw-4)...), "")
		acts = 2 + len(lines) // under the panel's edge and its title
		about = s.Panel(im.Name, "", append(lines, p.acts.view(on.s, aw-4, 3, p.right && !m.inMenu)...), aw, 0)
	} else {
		about = s.Panel(newImage, "", append([]string{""}, para("An image is macOS 27 already put together for one Mac. An installer or NetBoot that carries one installs in minutes.", aw-4, on.s.Base)...), aw, 0)
	}
	room := max(len(about), min(h, len(p.l.Items())+4)) // both end on the same row
	if lay.right == 0 {
		room = min(max(4, h-len(about)-1), len(p.l.Items())+4)
	}
	l := p.l
	l.SetDelegate(imageRow{on.s, !p.right && !m.inMenu})
	l.SetSize(w-4, max(1, room-4))
	list := s.Panel("Images", fmt.Sprint(len(p.all)), append([]string{""}, strings.Split(l.View(), "\n")...), w, room)
	var hits []hit
	from, to := l.Paginator.GetSliceBounds(len(l.Items()))
	for i := from; i < to; i++ {
		hits = append(hits, hit{strconv.Itoa(i), 0, 3 + i - from, w})
	}
	out := beside(lay, list, about, h)
	ax, ay := lay.left+gutter, 0
	if lay.right == 0 {
		ax, ay = 0, len(list)+1
	}
	if acts > 0 && (lay.right > 0 || len(out) > len(list)) {
		for i, r := range p.acts.rows {
			hits = append(hits, hit{"act:" + r.id, ax, ay + acts + i, aw})
		}
	}
	return out, hits
}

type imageRow struct {
	s       style.Styles
	focused bool
}

func (imageRow) Height() int                         { return 1 }
func (imageRow) Spacing() int                        { return 0 }
func (imageRow) Update(tea.Msg, *list.Model) tea.Cmd { return nil }

func (r imageRow) Render(w io.Writer, l list.Model, i int, it list.Item) {
	s, im := r.s, it.(imageItem)
	name, mark := s.Base, " "
	if i == l.Index() {
		name = s.Title
		if r.focused {
			mark = s.Focus.Render(s.Glyphs.Focus)
		}
	}
	note, size := s.Muted, engine.HumanSize(im.Bytes)
	switch {
	case im.new:
		size = ""
	case !im.Present:
		note, size = s.Warning, "not connected"
	}
	const last = 14
	fmt.Fprint(w, mark+" "+name.Render(cell(s.Glyphs, im.Name, l.Width()-2-last, false))+note.Render(cell(s.Glyphs, size, last, true)))
}
