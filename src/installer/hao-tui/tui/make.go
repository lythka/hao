package tui

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui/dialog"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// stage is how far the Make flow is. Make and Done are the job's: Done is an installer that was made.
type stage int

const (
	stageMac stage = iota
	stageDrive
	stagePlan
	stageMake
	stageDone
)

var stageNames = []string{"Mac", "Drive", "Plan", "Make", "Done"}

// makeFlow is the questions before the installer is made.
type makeFlow struct {
	stage stage
	c     Choices

	offer Offer

	macs  []engine.Choice
	mac   int
	macQ  *huh.Select[int]
	typed string // the Model Identifier of another Mac

	drives   []engine.Drive
	drive    int
	driveQ   *huh.Select[int] // nil when no drive can be used
	scanning bool
	scanned  int // which scan is the newest
	scanErr  error

	brief    *Brief
	briefErr error
	checking bool
	checked  int // which check is the newest
	erasing  int // which confirmation is being checked

	img   *Image // the image of the Mac the cursor is on: Installer.Image, asked once per model
	anim  stack  // what moves in the stack before the job
	chose pick   // the person's view of the stack
	step  int    // the step of Build it
}

type (
	drivesMsg struct {
		n      int
		drives []engine.Drive
		err    error
	}
	briefMsg struct {
		n     int
		brief Brief
		err   error
	}
	recheckMsg struct {
		n   int
		err error
	}
)

func (f *makeFlow) init(m *UI) {
	f.offer = m.o.Installer.Offer()
	f.macs = m.o.Installer.Macs()
	f.restyle(m)
}

func (f *makeFlow) loading() bool {
	return f.stage == stageDrive && f.scanning || f.stage == stagePlan && f.checking
}

// restyle makes the two questions again: huh keeps the styles a field was made with.
func (f *makeFlow) restyle(m *UI) {
	if len(f.macs) > 0 {
		opts := make([]huh.Option[int], len(f.macs))
		for i, c := range f.macs {
			opts[i] = huh.NewOption(c.Label, i) // how sure hao is of it is in the tile beside: an option is one line
		}
		f.macQ = question(m, "Which Mac will run macOS 27?", "", opts, &f.mac)
	}
	f.driveQ = nil
	var opts []huh.Option[int]
	for i, d := range f.drives {
		if d.Refusal == "" {
			opts = append(opts, huh.NewOption(d.ID+"  "+driveWords(d), i))
		}
	}
	if len(opts) > 0 {
		f.driveQ = question(m, driveAsk, "", opts, &f.drive) // what it needs is in the tile beside
	}
	f.resize(m)
}

const driveAsk = "Which USB drive?"

func (f *makeFlow) driveNeeds() string {
	return fmt.Sprintf("At least %.0f GB. It is erased.", float64(f.offer.Minimum)/1e9)
}

// question is a huh select used as a field: the model has its own enter and esc.
func question(m *UI, title, note string, opts []huh.Option[int], at *int) *huh.Select[int] {
	q := huh.NewSelect[int]().Title(title).Options(opts...).Value(at)
	if note != "" {
		q.Description(note)
	}
	km := huh.NewDefaultKeyMap()
	km.Select.Filter.SetEnabled(false)
	q.WithKeyMap(km)
	q.WithTheme(m.look.s.Huh())
	if m.inMenu {
		q.Blur()
	} else {
		q.Focus()
	}
	return q
}

// macNote says how sure hao is of a Mac.
func macNote(c engine.Choice) string {
	switch c.Kind {
	case "model":
		return "tested"
	case "other":
		return "not tested"
	case "generic":
		return "no graphics acceleration"
	}
	return c.Note
}

func (f *makeFlow) resize(m *UI) {
	w := m.lay.w
	if w >= pairFrom {
		w = cols12(w, 7, 5)[0]
	}
	for _, q := range []*huh.Select[int]{f.macQ, f.driveQ} {
		if q != nil && m.lay.w > 0 {
			q.WithWidth(w - 4)
		}
	}
	f.fillPlan(m, false)
	if m.lay.w > 0 {
		f.settle(m)
	}
}

// driveName is "SanDisk Ultra 62 GB".
func driveName(d engine.Drive) string { return d.Media + " " + size(d.Bytes) }

// scan reads the drives again.
func (f *makeFlow) scan(m *UI) tea.Cmd {
	f.scanning, f.scanErr = true, nil
	f.scanned++
	n, ctx, in := f.scanned, m.ctx, m.o.Installer
	return func() tea.Msg {
		ds, err := in.Drives(ctx)
		return drivesMsg{n, ds, err}
	}
}

// toPlan checks this Mac and the drive, and shows what will happen.
func (f *makeFlow) toPlan(m *UI) tea.Cmd {
	f.stage, f.checking, f.brief, f.briefErr = stagePlan, true, nil, nil
	f.checked++
	n, ctx, in, c := f.checked, m.ctx, m.o.Installer, f.c
	return func() tea.Msg {
		b, err := in.Brief(ctx, c)
		return briefMsg{n, b, err}
	}
}

func (f *makeFlow) result(m *UI, msg tea.Msg) tea.Cmd {
	defer f.settle(m)
	switch msg := msg.(type) {
	case drivesMsg:
		if msg.n != f.scanned {
			return nil // a newer look is on its way
		}
		f.scanning, f.scanErr = false, msg.err
		was := ""
		if f.drive < len(f.drives) {
			was = f.drives[f.drive].ID
		}
		f.drives, f.drive = nil, -1
		for _, d := range msg.drives {
			if d.Own { // never this Mac's own disks, whatever the list says
				continue
			}
			if i := len(f.drives); d.Refusal == "" && (f.drive < 0 || d.ID == was) {
				f.drive = i
			}
			f.drives = append(f.drives, d)
		}
		f.drive = max(0, f.drive)
		f.restyle(m)
	case briefMsg:
		if msg.n != f.checked {
			return nil
		}
		f.checking, f.briefErr = false, msg.err
		if msg.err == nil && strings.TrimSpace(msg.brief.Statement) == "" { // nobody goes on without having seen it
			f.briefErr = &work.Stop{What: "hao's files are not complete", Why: "the security statement is missing", Do: []string{"download hao again"}}
		}
		if f.briefErr == nil {
			f.brief = &msg.brief
		}
		f.fillPlan(m, true)
	case recheckMsg:
		d, ok := m.dialog.Get("erase").(*dialog.Typed)
		if !ok || msg.n != f.erasing {
			return nil
		}
		if msg.err != nil {
			st := stopOf(msg.err)
			d.Refuse(sentence(st.What)+".", sentence(st.Why), "Nothing was erased. Go back and choose the drive again.")
			return nil
		}
		m.dialog.Remove("erase")
		return m.begin(m.o.Installer.Make(f.c, f.brief.Target), pageMake)
	}
	return nil
}

func (f *makeFlow) key(m *UI, k tea.KeyPressMsg) tea.Cmd {
	defer f.settle(m)
	s := k.String()
	can, now := f.views(f.image(m))
	switch {
	case s == "v" && len(can) > 1:
		f.chose.next(f.stage, now, can)
		return nil
	case now == byBuild && (s == "left" || s == "right"):
		f.step = max(0, min(len(f.image(m).Words.Steps)-1, f.step+map[string]int{"left": -1, "right": 1}[s]))
		return nil
	}
	switch f.stage {
	case stageMac:
		if s != "enter" {
			f.macQ.Update(k)
			return nil
		}
		if f.macs[f.mac].Kind == "other" {
			m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: "model", Title: "Which Mac is it?", Label: "Model Identifier", Verb: "choose this Mac",
				Text: []string{"On the other Mac: " + whereModel},
				Problem: func(v string) string {
					if !modelID(v) {
						return "Type it as System Report shows it, for example MacBookAir5,2"
					}
					return ""
				}}, f.typed, "MacBookAir5,2"))
			return nil
		}
		f.c.Mac = f.macs[f.mac]
		f.stage = stageDrive
		return f.scan(m)
	case stageDrive:
		switch s {
		case "esc":
			f.stage = stageMac
		case "r":
			return f.scan(m)
		case "enter":
			if f.driveQ == nil || f.scanning {
				return nil
			}
			f.c.Drive = f.drives[f.drive]
			return f.toPlan(m)
		default:
			if f.driveQ != nil {
				f.driveQ.Update(k)
			}
		}
	case stagePlan:
		switch s {
		case "esc":
			f.checked++ // a check that is still running is not shown any more
			f.stage, f.checking = stageDrive, false
			return f.scan(m)
		case "r":
			return f.toPlan(m)
		case "enter":
			if f.ready() {
				f.askErase(m)
			}
		default:
			m.plan, _ = m.plan.Update(k)
		}
	}
	return nil
}

// model takes the Model Identifier of another Mac.
func (f *makeFlow) model(m *UI, id string) tea.Cmd {
	f.typed = strings.TrimSpace(id)
	f.c.Mac = f.macs[f.mac]
	f.c.Mac.Model = f.typed
	for _, c := range f.macs {
		if c.Model == f.typed {
			f.c.Mac = c
		}
	}
	f.stage = stageDrive
	return f.scan(m)
}

// modelID reports letters, digits, a comma and digits: MacBookAir5,2.
func modelID(v string) bool {
	a, b, ok := strings.Cut(strings.TrimSpace(v), ",")
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	family := strings.TrimRight(a, "0123456789")
	return ok && digits(b) && family != "" && family != a && !strings.ContainsAny(v, "/\\ .")
}

// ready reports a plan that may be carried out: every check has answered and none of them stops it.
func (f *makeFlow) ready() bool {
	if f.checking || f.brief == nil {
		return false
	}
	_, stops := problems(f.brief.Checks)
	return !stops
}

// askErase asks for the drive's name. Nothing short of it starts the job.
func (f *makeFlow) askErase(m *UI) {
	d := f.c.Drive
	m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: "erase", Title: "Erase " + d.ID + "?", Danger: true,
		Text:  []string{"Everything on " + driveName(d) + " is lost. The files are downloaded first."},
		Label: "Type " + d.ID + " to go on", Verb: "erase it and make the installer",
		Problem: func(v string) string {
			if engine.Normalize(strings.TrimSpace(v)) != d.ID {
				return "That is not the drive's name. Type " + d.ID
			}
			return ""
		}}, "", ""))
}

// confirmed looks at the drive again, now that its name was typed.
func (f *makeFlow) confirmed(m *UI, d *dialog.Typed) tea.Cmd {
	if m.run.running() {
		m.dialog.Remove("erase")
		return m.begin(Task{}, pageMake) // says that one is running
	}
	d.Busy("Checking the drive again")
	f.erasing++
	n, ctx, in, t := f.erasing, m.ctx, m.o.Installer, f.brief.Target
	return func() tea.Msg { return recheckMsg{n, in.Recheck(ctx, t)} }
}

// again starts over after an installer was made: the Mac stays chosen, a drive is asked for.
func (f *makeFlow) again(*UI) { f.stage, f.brief = stageDrive, nil }

// at is the stage the rail shows.
func (f *makeFlow) at(r *run) stage {
	switch {
	case !r.installer():
		return f.stage
	case r.done && r.err == nil:
		return stageDone
	}
	return stageMake
}

func (f *makeFlow) keys() []key.Binding {
	out := f.stageKeys()
	if can, now := f.views(f.img); len(can) > 1 && f.img != nil {
		if now == byBuild {
			out = append(out, dialog.Key("←→", "step", "left", "right"))
		}
		out = append(out, dialog.Key("v", can[(slices.Index(can, now)+1)%len(can)].name()))
	}
	return out
}

func (f *makeFlow) stageKeys() []key.Binding {
	move := dialog.Key("↑↓", "move", "up", "down")
	switch f.stage {
	case stageMac:
		return []key.Binding{move, dialog.Key("enter", "choose")}
	case stageDrive:
		out := []key.Binding{dialog.Key("r", "look again"), dialog.Key("esc", "back")}
		if f.driveQ != nil && !f.scanning {
			out = append([]key.Binding{move, dialog.Key("enter", "choose")}, out...)
		}
		return out
	}
	out := []key.Binding{dialog.Key("r", "check again"), dialog.Key("esc", "back")}
	if f.ready() {
		out = append([]key.Binding{dialog.Key("enter", "erase and make")}, out...)
	}
	return out
}

// pick is a click on an answer: it moves there, and a second one goes on.
func (f *makeFlow) pick(m *UI, i int) tea.Cmd {
	q, at := f.macQ, f.mac
	if f.stage == stageDrive {
		q, at = f.driveQ, 0
		for n, d := 0, 0; d < f.drive; d++ {
			if f.drives[d].Refusal == "" {
				n++
				at = n
			}
		}
	}
	if i == at {
		return f.key(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	for ; at < i; at++ {
		q.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	for ; at > i; at-- {
		q.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	}
	return nil
}

// options are the rows of the answers that can be chosen, from the top of the stage: under the question, and what it says
// about the drive.
func (f *makeFlow) options() []int {
	n, from := 0, 1
	switch {
	case f.stage == stageMac:
		n = len(f.macs)
	case f.stage == stageDrive && f.driveQ != nil && f.scanErr == nil:
		from = 2
		for _, d := range f.drives {
			if d.Refusal == "" {
				n++
			}
		}
	}
	out := make([]int, n)
	for i := range out {
		out[i] = from + i
	}
	return out
}

// rail is the five stages with their marks and the answers given, bright, a thin rule in the border's colour between them.
func (f *makeFlow) rail(m *UI, w int) string {
	s, at := m.look.s, f.at(m.run)
	chosen := map[stage]string{stageMac: f.c.Mac.Model, stageDrive: f.c.Drive.ID}
	draw := func(answers bool, join int) string {
		var out strings.Builder
		for i, n := range stageNames {
			here := stage(i)
			if i > 0 { // a thin rule in the border's colour: not a bar's glyph
				line := "─"
				if s.Glyphs.Tier < style.TierUnicode {
					line = "-"
				}
				out.WriteString(" " + s.Separator.Render(strings.Repeat(line, join)) + " ")
			}
			mark, name := s.Mark(engine.Waiting), s.Muted
			switch {
			case here < at || at == stageDone:
				mark, name = s.Mark(engine.OK), s.Base
			case here == at && at == stageMake && m.run.done:
				mark, name = s.Mark(engine.Fail), s.Title
			case here == at:
				mark, name = s.Mark(engine.Active), s.Title
			}
			out.WriteString(mark + name.Render(" "+n))
			if c := chosen[here]; answers && here < at && c != "" {
				out.WriteString(s.Title.Render("  " + c))
			}
		}
		return out.String()
	}
	for _, try := range []struct {
		answers bool
		join    int
	}{{true, 4}, {true, 3}, {false, 3}} {
		if row := draw(try.answers, try.join); lipgloss.Width(row) <= w {
			return row
		}
	}
	return draw(false, 2)
}

// view is the stage in H rows.
func (f *makeFlow) view(m *UI, h int) []string {
	rows, _ := f.compose(m, h)
	return rows
}

// image is the image for the Mac the cursor is on, or the one chosen.
func (f *makeFlow) image(m *UI) *Image {
	model := f.c.Mac.Model
	if f.stage == stageMac && f.mac < len(f.macs) {
		model = f.macs[f.mac].Model
		if f.macs[f.mac].Kind == "other" {
			model = f.typed
		}
	}
	im := Image{}
	if f.img != nil && f.img.Model == model {
		im = *f.img
	} else {
		im = m.o.Installer.Image(model) // no IO: settle keeps it
	}
	if f.stage >= stageDrive && f.drive < len(f.drives) && f.driveQ != nil {
		im.Drive = f.drives[f.drive]
	}
	return &im
}

// views are the stack's readings on this step, and the one it shows: by size where the image was measured.
func (f *makeFlow) views(im *Image) (can []view, now view) {
	can = []view{byOrder}
	if im.sized() {
		can = []view{bySize, byOrder}
	}
	if f.stage == stagePlan && len(im.Words.Steps) > 0 {
		can = append(can, byBuild)
	}
	return can, f.chose.of(f.stage, bySize, can)
}

// settle aims the stack's motion at this step.
func (f *makeFlow) settle(m *UI) {
	im := f.image(m)
	f.img = &Image{}
	*f.img = *im
	_, v := f.views(im)
	f.anim.aim(bricks(im, nil), v, -1, f.step, m.look.motion)
}

// scene is the stack before the job: the image as it will be.
func (f *makeFlow) scene(m *UI) scene {
	im := f.image(m)
	_, v := f.views(im)
	sc := scene{im: im, ks: bricks(im, nil), v: v, at: -1, picture: true, step: f.step, spin: m.spin.View(), now: m.clock}
	if f.stage == stageDrive && im.Drive.ID != "" {
		sc.plate = plate{name: im.Drive.ID, rest: driveWords(im.Drive)}
	} else if v != bySize {
		name, line := im.mac()
		sc.plate = plate{name: name, rest: line}
	}
	return sc
}

// stackPanel is the stack in a panel W by H, with what the step adds under it: the parts of the Mac it covers, or Build it's
// step.
func stackPanel(l *look, st *stack, sc scene, foot []string, w, h int) ([]string, []place) {
	on := surface(l)
	inner := w - 4
	if sc.v == byBuild {
		foot = append([]string{""}, st.buildSay(on, sc, inner)...)
	}
	rows, hits := st.render(on, sc, inner, h-2-len(foot))
	var places []place
	for _, t := range hits {
		places = append(places, place{"layer:" + itoa(t.i), 2 + t.x, 1 + t.y, t.w})
	}
	if len(foot) > 0 {
		rows = append(fit(rows, inner, max(len(rows), h-2-len(foot)), ""), foot...)
	}
	return l.s.Panel("", "", rows, w, h), places
}

// compose is the step in H rows, and where its answers and its action are.
func (f *makeFlow) compose(m *UI, h int) ([]string, []place) {
	l, w := &m.look, m.lay.w
	sc := f.scene(m)
	right := func(w, h int) ([]string, []place) { return stackPanel(l, &f.anim, sc, nil, w, h) }
	facts := f.facts(m)
	// go is the next band's action: a click on it is enter.
	withGo := func(rows []string, places []place, next []string) ([]string, []place) {
		for i, row := range next {
			places = append(places, place{"go", 0, len(rows) - len(next) + i, ansiWidth(row)})
		}
		return rows, places
	}
	switch f.stage {
	case stageMac:
		next := nextBand(l, l.s.Action.Render(" enter ")+l.s.Base.Render("  choose this Mac"), "Next: the USB drive.")
		rows, places := bands(l, w, h, facts, f.macPanel(m), right, next)
		return withGo(rows, places, next)
	case stageDrive:
		var next []string
		if f.driveQ != nil && !f.scanning {
			next = nextBand(l, l.s.Action.Render(" enter ")+l.s.Base.Render("  choose "+f.drives[f.drive].ID), "Next: what it takes, before anything is erased.")
		}
		rows, places := bands(l, w, h, facts, f.drivePanel(m), right, next)
		return withGo(rows, places, next)
	}
	var next []string
	if !f.checking {
		next = nextBand(l, f.action(m), "")
	}
	rows, places := bands(l, w, h, facts, f.planPanel(m), right, next)
	if !f.ready() {
		return rows, places
	}
	return withGo(rows, places, next)
}

// facts are the step's tiles.
func (f *makeFlow) facts(m *UI) []tile {
	on := surface(&m.look)
	ok := on.s.Mark(engine.OK)
	release := tile{"Release", m.o.Version, m.o.Channel, ""}
	switch f.stage {
	case stageMac:
		return m.firstTiles() // this Mac, the release, the Mac it is for, the time
	case stageDrive:
		return []tile{{"For", f.c.Mac.Model, macNote(f.c.Mac), ok}, {"Drive", "at least " + size(f.offer.Minimum), "it is erased", on.s.Mark(engine.Warn)}, release}
	}
	b := f.brief
	if b == nil {
		return []tile{{"For", f.c.Mac.Model, macNote(f.c.Mac), ok}, {"Drive", f.c.Drive.ID, driveWords(f.c.Drive), ""}, release}
	}
	download := tile{"Download", size(b.Download), fmt.Sprintf("%d files, each checked", b.Files), ""}
	if b.Files == 0 {
		download = tile{"Download", "nothing", "every file is here", ok}
	}
	space := tile{"Space", size(b.Need), "of " + size(b.Free) + " free", ok}
	if bad, _ := problems(b.Checks); slices.ContainsFunc(bad, func(c engine.Check) bool { return c.Name == "disk" }) {
		space.mark = on.s.Mark(engine.Fail)
	}
	out := []tile{download, space}
	if b.Minutes > 0 {
		out = append(out, tile{"Time", fmt.Sprintf("%d min", b.Minutes), "after the download", ""})
	}
	return append(out, release)
}

// covered are the parts of a Mac and whether the release has drivers for them: what the Mac gets.
func covered(l *look, parts []engine.Check, w int) []string {
	var out [][]string
	for _, c := range parts {
		detail := c.Detail
		if detail == "" && c.State == engine.OK {
			detail = "drivers in the release"
		}
		out = append(out, []string{l.s.Mark(c.State), c.Name, detail})
	}
	return append([]string{l.s.Muted.Render("What this Mac gets")}, style.Grid(out, w, lipgloss.NewStyle().Width(2), l.s.Base.Width(12), l.s.Muted)...)
}

// surface is the look on a panel.
func surface(l *look) *look {
	on := *l
	on.s = l.s.OnSurface()
	return &on
}

// whereModel is where a Mac says what it is.
const whereModel = "Apple menu, About This Mac, More Info, System Report."

// macPanel is the first question; how to find a Mac's model; how sure hao is of the chosen one; and what it gets: the parts
// of it the release has drivers for.
func (f *makeFlow) macPanel(m *UI) panelFn {
	return func(w, h int) ([]string, []place) {
		on := surface(&m.look)
		s, inner := on.s, w-4
		lines := strings.Split(f.macQ.View(), "\n")
		var places []place
		for i := range f.macs {
			places = append(places, place{"option:" + itoa(i), 2, 1 + 1 + i, inner})
		}
		c := f.macs[f.mac]
		sure := "hao was installed and started on this model, and its parts were checked."
		if c.Kind != "model" {
			sure = sentence(c.Note) + "."
		}
		b := blocks{
			append([]string{s.Muted.Render("Model Identifier")}, para("On the Mac it is for: "+whereModel, inner, s.Base)...),
			append([]string{s.Muted.Render(sentence(macNote(c)))}, para(sure, inner, s.Base)...),
		}
		if parts := m.o.Installer.Drivers(cmp.Or(c.Model, f.typed)); len(parts) > 0 {
			b = append(b, covered(on, parts, inner))
		}
		more, _ := b.fit(h - 2 - len(lines) - 1)
		return m.look.s.Panel("", "", append(append(lines, ""), spaced(more, h-2-len(lines)-1)...), w, h), places
	}
}

// spaced gives the groups of LINES (blank rows between them) one more blank row each while they fit in H rows: a panel
// uses its height as a list does, with room between groups, not empty rows at its foot.
func spaced(lines []string, h int) []string {
	gaps := 0
	for _, l := range lines {
		if l == "" {
			gaps++
		}
	}
	if gaps == 0 || len(lines)+gaps > h*3/4 {
		return lines
	}
	var out []string
	for _, l := range lines {
		out = append(out, l)
		if l == "" {
			out = append(out, "")
		}
	}
	return out
}

// driveWords are a drive's name and size: "SanDisk Ultra  62 GB".
func driveWords(d engine.Drive) string {
	if d.ID == "" {
		return ""
	}
	return strings.TrimSpace(d.Media + "  " + size(d.Bytes))
}

// refusal is why a drive cannot be used, in short words.
func refusal(d engine.Drive, minimum int64) string {
	switch {
	case strings.HasPrefix(d.Refusal, "too small"):
		return size(d.Bytes) + ", needs " + size(minimum)
	case strings.HasPrefix(d.Refusal, "virtual"):
		return "a disk image, not a drive"
	case strings.HasPrefix(d.Refusal, "internal"):
		return "inside this Mac"
	}
	return d.Refusal
}

// drivePanel is the second question, the drives that cannot be used and why, and what happens to the one chosen.
func (f *makeFlow) drivePanel(m *UI) panelFn {
	return func(w, h int) ([]string, []place) {
		on, l := surface(&m.look), &m.look
		s, inner := on.s, w-4
		var lines []string
		var places []place
		switch {
		case f.scanning && len(f.drives) == 0:
			lines = []string{s.Title.Render(driveAsk), "", m.spin.View() + s.Base.Render(" Looking for drives")}
		case f.scanErr != nil:
			lines = []string{s.Title.Render(driveAsk), "", s.Error.Render(s.Glyphs.Cross + " The drives could not be read")}
			lines = append(lines, para(sentence(stopOf(f.scanErr).Why), inner, s.Base)...)
			lines = append(lines, "", s.Base.Render("Unplug the drive, plug it in again and press r."))
		case f.driveQ == nil:
			lines = []string{s.Title.Render(driveAsk), s.Muted.Render(f.driveNeeds()), "", s.Base.Render("Plug one in, then press r.")}
		default:
			lines = strings.Split(f.driveQ.View(), "\n")
			n := 0
			for _, d := range f.drives {
				if d.Refusal == "" {
					places = append(places, place{"option:" + itoa(n), 2, 1 + 2 + n, inner})
					n++
				}
			}
		}
		b := blocks{} // why a drive cannot be used first: where there is little room, that is what is kept
		refused := [][]string{{"", s.Muted.Render("Drive"), s.Muted.Render("Name"), s.Muted.Render("Size"), s.Muted.Render("Why")}}
		for _, d := range f.drives {
			if d.Refusal != "" {
				refused = append(refused, []string{s.Mark(engine.Fail), d.ID, d.Media, size(d.Bytes), refusal(d, f.offer.Minimum)})
			}
		}
		if len(refused) > 1 {
			b = append(b, append([]string{s.Muted.Render("Cannot be used")}, style.Grid(refused, inner, lipgloss.NewStyle().Width(2),
				s.Base.Width(8), s.Base.PaddingRight(2), s.Base.Align(lipgloss.Right).PaddingRight(3), s.Muted)...))
		}
		if f.driveQ != nil && f.drive < len(f.drives) && f.scanErr == nil { // the chosen drive, and what happens to it
			d := f.drives[f.drive]
			b = append(b, append([]string{s.Muted.Render("This drive")}, facts(s, [][2]string{{"Drive", d.ID + "  " + d.Media},
				{"Size", size(d.Bytes) + ", needs " + size(f.offer.Minimum)}, {"Becomes", "HAOBOOT: OpenCore and the Recovery"},
				{"", "HAO: hao and the installation files"}, {"Erased", "only after you type its name"}}, inner)...))
		}
		more, _ := b.fit(h - 2 - len(lines) - 1)
		return l.s.Panel("", "", append(append(lines, ""), spaced(more, h-2-len(lines)-1)...), w, h), places
	}
}

// planPanel is what the plan says, in the plan's viewport: problems first, what is downloaded, and the security facts.
func (f *makeFlow) planPanel(m *UI) panelFn {
	return func(w, h int) ([]string, []place) {
		s, on := m.look.s, surface(&m.look)
		switch {
		case f.checking:
			return s.Panel("", "", []string{m.spin.View() + on.s.Base.Render(" Checking this Mac and the drive")}, w, h), nil
		case f.briefErr != nil:
			st := stopOf(f.briefErr)
			body := []string{on.s.Error.Render(s.Glyphs.Cross + " " + sentence(st.What))}
			body = append(body, para(sentence(st.Why)+".", w-4, on.s.Base)...)
			return s.Panel("", "", append(body, steps(on, st.Do, min(w-4, prose))...), w, h), nil
		}
		lines := strings.Split(m.plan.View(), "\n")
		if m.plan.TotalLineCount() > m.plan.Height() {
			lines = append(lines, on.s.Muted.Render("↑↓ for the rest"))
		}
		return s.Panel("", "", lines, w, h), nil
	}
}

// action is the one thing the plan asks for. Its edge runs from amber to red, as the question's does that comes next.
func (f *makeFlow) action(m *UI) string {
	s := m.look.s
	if !f.ready() {
		return s.Error.Render(s.Glyphs.Cross+" Not ready.") + s.Base.Render(" Solve the problem above, then press r.")
	}
	does := "Erase " + f.c.Drive.ID + " and make the installer"
	if m.lay.h < 28 {
		return s.Action.Render(" enter ") + s.Title.Render("  "+does)
	}
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2)
	if !s.NoColor {
		amber, red := lipgloss.Color(s.Tokens.Warning), lipgloss.Color(s.Tokens.Error)
		st = st.BorderForegroundBlend(amber, red, amber).BorderBackground(lipgloss.Color(s.Tokens.BG))
	}
	return st.Render(s.Action.Render(" enter ") + s.Title.Render("  "+does))
}

// planRows is how many rows the plan's panel has inside it, from the page's size: what fillPlan sizes the viewport to.
func (f *makeFlow) planRows(m *UI) int {
	h := m.lay.h - 2 // the rail and a blank row
	h -= factsHeight(len(f.facts(m)), m.lay.w, h)
	h -= 1 + lipgloss.Height(f.action(m)) // the next band
	if m.lay.w < pairFrom {
		h -= narrowStack(h) + 1
	}
	return h - 2 // the panel's padding
}

// fillPlan lays the plan's text out for the window. TOP goes back to its start.
func (f *makeFlow) fillPlan(m *UI, top bool) {
	if f.brief == nil || m.lay.w <= 0 {
		return
	}
	w := m.lay.w
	if w >= pairFrom {
		w = cols12(w, 7, 5)[0]
	}
	text := f.planText(m, w-4)
	h := f.planRows(m)
	if len(text) > h {
		h-- // a row that says there is more
	}
	m.plan.SetWidth(w - 4)
	m.plan.SetHeight(max(1, min(h, len(text))))
	m.plan.SetContentLines(text)
	if top {
		m.plan.GotoTop()
	}
}

// planText is what the plan says: the problems, what is downloaded from where, the security facts as rows and the
// release's warning.
func (f *makeFlow) planText(m *UI, w int) []string {
	on, b := surface(&m.look), f.brief
	s := on.s
	var out []string
	bad, _ := problems(b.Checks)
	var warn []engine.Check
	for _, c := range bad {
		if c.Name == "release" && c.State == engine.Warn {
			warn = append(warn, c)
			continue
		}
		for i, t := range even(sentence(c.Name)+": "+strings.TrimSuffix(c.Detail, ".")+".", min(w, prose)-2) {
			mark := "  "
			if i == 0 {
				mark = s.Mark(c.State) + " "
			}
			out = append(out, mark+s.Base.Render(t))
		}
		if c.Fix != "" {
			for _, t := range even(sentence(c.Fix)+".", min(w, prose)-2) {
				out = append(out, "  "+s.Muted.Render(t))
			}
		}
		out = append(out, "")
	}
	if f.c.Image != nil {
		out = append(out, facts(s, [][2]string{{"Image", f.c.Image.Name}}, w)...)
		out = append(out, "")
	}
	out = append(out, security(on, b.Statement, w)...) // what it costs first: the risk, then the release, then the bytes
	for _, c := range warn {
		version, isTest := strings.CutSuffix(c.Detail, " is a test release")
		if !isTest {
			out = append(out, "", s.Mark(engine.Warn)+s.Base.Render(" "+sentence(c.Detail)+"."))
			continue
		}
		out = append(out, "", s.Mark(engine.Warn)+s.Muted.Render(" Test release  ")+s.Title.Render(version))
	}
	if b.Files > 0 {
		out = append(out, "", spread(s.Title.Render("What is downloaded"), s.Title.Render(size(b.Download)), w))
		out = append(out, bySource(on, f.offer.Sources, w)...)
	}
	return out
}

// bySource is what is downloaded from each of the four sources: a bar in their colours and a row for each, and what the
// tools are, which are no source of macOS.
func bySource(l *look, b [5]int64, w int) []string {
	s, g := l.s, l.s.Glyphs
	var sizes []int64
	var srcs []int
	for i, n := range b[:4] {
		if n > 0 {
			sizes, srcs = append(sizes, n), append(srcs, i)
		}
	}
	if len(srcs) == 0 {
		return nil
	}
	cells := spread1(sizes, w)
	var bar strings.Builder
	var rows []string
	for j, i := range srcs {
		full := g.Fill
		if s.NoColor { // the letter of its name, so that the parts are told apart
			full = engine.OriginNames[i][:1]
		}
		bar.WriteString(ink(l, origin(l, i)).Render(strings.Repeat(full, cells[j])))
		rows = append(rows, ink(l, origin(l, i)).Render(g.Swatch)+" "+s.Base.Render(cell(g, engine.OriginNames[i], 14, false))+s.Title.Render(cell(g, size(b[i]), 8, true)))
	}
	if t := b[engine.OriginTools]; t > 0 {
		row := "  " + s.Muted.Render(cell(g, "Tools", 14, false)) + s.Muted.Render(cell(g, size(t), 8, true))
		if remark := "  not part of macOS"; ansiWidth(row)+len(remark) <= w { // a remark that does not fit is left out, not cut
			row += s.Muted.Render(remark)
		}
		rows = append(rows, row)
	}
	return append([]string{bar.String(), ""}, rows...)
}

// security is the reduced-security statement as rows: the four things that are off or relaxed and what to do. A statement
// that does not hold those facts is shown whole, as it is written.
func security(l *look, statement string, w int) []string {
	s := l.s
	text := strings.Join(strings.Fields(statement), " ")
	title, rest := "Reduced security", text
	if head, tail, ok := strings.Cut(text, ". "); ok && len(head) < 40 { // the statement starts with its own heading
		title, rest = head, tail
	}
	head := s.Mark(engine.Warn) + s.Title.Render(" "+title)
	facts := []struct{ has, label, value string }{
		{"System Integrity Protection is partly off", "System Integrity Protection", "partly off"},
		{"code-signature enforcement) is relaxed", "Code-signature enforcement (AMFI)", "relaxed"},
		{"sealed system volume", "Sealed system volume", "off"},
		{"Secure Boot are off", "Secure Boot", "off"},
	}
	for _, f := range facts {
		if !strings.Contains(rest, f.has) {
			return append([]string{head}, para(rest, w, s.Base)...)
		}
	}
	out := []string{head}
	if lead, _, ok := strings.Cut(rest, ". System Integrity"); ok {
		out = append(out, para(sentence(strings.TrimPrefix(lead, "hao is "))+".", w-2, s.Base)...)
	}
	lw := 0
	for _, f := range facts {
		lw = max(lw, len(f.label))
	}
	for _, f := range facts {
		out = append(out, "  "+s.Muted.Render(cell(s.Glyphs, f.label, lw+3, false))+s.Warning.Render(f.value))
	}
	if i := strings.Index(rest, "Install it only"); i >= 0 {
		out = append(out, "  "+s.Title.Render("Use a Mac that holds nothing you need to protect."))
		if !strings.HasPrefix(rest[i:], "Install it only on a Mac that holds nothing you need to protect.") {
			out = append(out, para(rest[i:], w-2, s.Base)...)
		}
	}
	return out
}

// driverWords is "graphics, Wi-Fi, audio", and what there is none for.
func driverWords(parts []engine.Check) string {
	var have, none []string
	for _, c := range parts {
		name := c.Name
		if !strings.Contains(name, "-") && !strings.HasPrefix(name, "USB") {
			name = strings.ToLower(name)
		}
		if c.State == engine.OK {
			have = append(have, name)
		} else {
			none = append(none, name)
		}
	}
	out := strings.Join(have, ", ")
	if len(none) > 0 {
		out = strings.TrimPrefix(out+"; none for "+strings.Join(none, ", "), "; ")
	}
	return out
}

// DriveRefused is the answer of an Installer whose drive may not be erased any more. WHY is engine.Recheck's reason.
func DriveRefused(disk, why string) error {
	return &work.Stop{What: "the drive " + disk + " may not be erased", Why: why, Left: "nothing was erased",
		Do: []string{"plug in the drive you want to use and choose it again"}, Err: errors.New(why)}
}
