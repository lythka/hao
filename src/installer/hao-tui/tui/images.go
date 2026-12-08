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
	case "enter":
		if p.current() == nil {
			p.startNew(m)
			return nil
		}
		return p.do(m, "put") // the main action; the others are at the right
	case "right":
		if p.current() != nil {
			p.right = true
			p.acts.to("put")
		}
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
	out := []key.Binding{dialog.Key("↑↓", "move", "up", "down")}
	if p.current() != nil {
		out = append(out, dialog.Key("←→", "list or actions", "left", "right"))
	}
	if n := p.next(); n.does != "" {
		out = append(out, dialog.Key("enter", n.does))
	}
	if p.right {
		out = append(out, dialog.Key("esc", "back"))
	}
	return append(out, dialog.Key("n", "new image"), dialog.Key("d", "delete the chosen image"), dialog.Key("r", "look again"))
}

// next is enter here, and what follows it.
func (p *imagesPage) next() next {
	switch {
	case p.right:
		then := map[string]string{"put": "the installer carries it", "verify": "every part against its sha256", "delete": "you type its name first"}[p.acts.id()]
		return next{does: strings.ToLower(p.acts.rows[p.acts.l.Index()].name), then: then, erases: p.acts.id() == "delete"}
	case p.current() != nil:
		return next{does: "put on an installer", then: "verify or delete it at the right"}
	case p.loading && len(p.all) == 0:
		return next{}
	}
	return next{does: "build an image", then: "for the Mac hao is set up for, or another"}
}

func (p *imagesPage) view(m *UI, h int) []string {
	out, _ := p.draw(m, h)
	return out
}

// tiles are the images' facts: how many there are, the room they take, and the chosen one's Mac and check.
func (p *imagesPage) tiles(m *UI) []tile {
	on := surface(&m.look).s
	var bytes int64
	gone := 0
	for _, im := range p.all {
		if im.Present {
			bytes += im.Bytes
		} else {
			gone++
		}
	}
	count := tile{"Images", fmt.Sprint(len(p.all)), "all connected", on.Mark(engine.OK)}
	if gone > 0 {
		count.status, count.mark = fmt.Sprintf("%d not connected", gone), on.Mark(engine.Warn)
	}
	out := []tile{count, {"Space", engine.HumanSize(bytes), "on the connected drives", ""}}
	if im := p.current(); im != nil {
		check := tile{"Checked", "not yet", "verify it at the right", ""}
		if v := im.Verified; v != nil && v.OK {
			check = tile{"Checked", v.At.Format("2006-01-02"), "every part is right", on.Mark(engine.OK)}
		} else if v != nil {
			check = tile{"Checked", "damaged", v.Text, on.Mark(engine.Fail)}
		}
		out = append(out, tile{"For", im.Model, im.Release, ""}, check)
	}
	return out
}

// draw is the page in H rows, and where its rows can be clicked: the facts, the work band (the images; the chosen one and
// what can be done with it), the next band.
func (p *imagesPage) draw(m *UI, h int) ([]string, []hit) {
	s, l, on := m.look.s, m.lay, surface(&m.look)
	var facts []string
	if !p.loading || len(p.all) > 0 {
		facts = factsBand(s, l, p.tiles(m))
	}
	nx := p.next()
	_, f, wk, n := bandRows(h, false, len(facts) > 0, nx.there(), 10)
	if f == 0 {
		facts = nil
	}
	y := 0
	if facts != nil {
		y = f + 1
	}
	var nb []string
	if n > 0 {
		nb = nx.band(s, l.w)
	}
	var hits []hit
	left := func(w, h int) []string {
		hits = hits[:0] // pair may draw it twice
		panel := func(lines ...string) []string { return s.Panel("Images", "", append([]string{""}, lines...), w, h) }
		switch {
		case p.loading && len(p.all) == 0:
			return panel(m.spin.View() + on.s.Base.Render(" Looking for images"))
		case p.err != nil:
			return panel(append([]string{on.s.Error.Render(s.Glyphs.Cross + " The images could not be read")}, words(sentence(stopOf(p.err).Why)+".", w-4, on.s.Base)...)...)
		}
		ll := p.l
		ll.SetDelegate(imageRow{on.s, !p.right && !m.inMenu})
		rows := len(ll.Items())
		if h > 0 {
			rows = max(1, min(rows, h-4))
		}
		ll.SetSize(w-4, rows)
		from, to := ll.Paginator.GetSliceBounds(len(ll.Items()))
		for i := from; i < to; i++ {
			hits = append(hits, hit{strconv.Itoa(i), 0, y + 3 + i - from, w, 1})
		}
		return s.Panel("Images", fmt.Sprint(len(p.all)), append([]string{""}, strings.Split(ll.View(), "\n")...), w, h)
	}
	acts := 0 // the actions' first row in the right panel
	right := func(w, h int) []string {
		im := p.current()
		if im == nil {
			return s.Panel(newImage, "", append([]string{""}, words("An image is macOS 27 already put together for one Mac. An installer or NetBoot that carries one installs in minutes.", w-4, on.s.Base)...), w, h)
		}
		facts := []engine.Row{{Label: "Size", Value: engine.HumanSize(im.Bytes)}, {Label: "Where", Value: im.Path}}
		if !im.Present {
			facts[0].Value = "not connected"
		}
		lines := append(append([]string{""}, rows(on.s, facts, w-4)...), "")
		acts = 2 + len(lines)
		return s.Panel(im.Name, "", append(lines, p.acts.view(on.s, w-4, 3, p.right && !m.inMenu)...), w, h)
	}
	work, ax, ay := pair(l, wk, left, right)
	if acts > 0 && ax >= 0 {
		for i, r := range p.acts.rows {
			hits = append(hits, hit{"act:" + r.id, ax, y + ay + acts + i, l.about(), 1})
		}
	}
	return column(h, facts, work, nb), hits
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
