package tui

import (
	"cmp"
	"errors"
	"fmt"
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

	board work.Board // the installer before it is made
	bytes map[work.LayerID]int64
	stack stack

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
	p := m.o.Installer.Preview()
	f.board.Apply(work.Began{Plan: p.Plan})
	f.bytes = p.Bytes
	f.macs = m.o.Installer.Macs()
	f.restyle(m)
}

func (f *makeFlow) loading() bool {
	return f.stage == stageDrive && f.scanning || f.stage == stagePlan && f.checking
}

// restyle makes the two questions again: huh keeps the styles a field was made with.
func (f *makeFlow) restyle(m *UI) {
	s := m.look.s
	if len(f.macs) > 0 {
		opts := make([]huh.Option[int], len(f.macs))
		for i, c := range f.macs {
			name, id, _ := strings.Cut(c.Label, " · ")
			opts[i] = option(s, name, strings.TrimPrefix(id+", "+macNote(c), ", "), i)
		}
		f.macQ = question(s, opts, &f.mac)
	}
	f.driveQ = nil
	var opts []huh.Option[int]
	for i, d := range f.drives {
		if d.Refusal == "" {
			opts = append(opts, option(s, driveName(d), d.ID, i))
		}
	}
	if len(opts) > 0 {
		f.driveQ = question(s, opts, &f.drive)
	}
	f.resize(m)
}

// optionRows is the height of an answer: its name, what there is to know about it, and a blank row.
const optionRows = 3

func option(s style.Styles, name, note string, i int) huh.Option[int] {
	return huh.NewOption(name+"\n"+s.Muted.Render(note)+"\n", i)
}

// question is a huh select used as a field: the model has its own enter and esc.
func question(s style.Styles, opts []huh.Option[int], at *int) *huh.Select[int] {
	q := huh.NewSelect[int]().Options(opts...).Value(at)
	km := huh.NewDefaultKeyMap()
	km.Select.Filter.SetEnabled(false)
	q.WithKeyMap(km)
	q.WithTheme(huh.ThemeFunc(func(dark bool) *huh.Styles { // one mark at the chosen row, no bar beside the whole question
		t := s.Huh().Theme(dark)
		t.Focused.Base = lipgloss.NewStyle()
		t.Focused.SelectSelector = s.Focus.SetString(s.Glyphs.Focus + " ")
		t.Focused.SelectedOption = t.Focused.SelectedOption.Bold(false)
		return t
	}))
	q.Focus()
	return q
}

// macNote says how sure hao is of a Mac, in a person's words.
func macNote(c engine.Choice) string {
	switch c.Kind {
	case "model":
		return "tested with hao"
	case "other":
		return "Not tested yet"
	}
	return c.Note
}

func (f *makeFlow) resize(m *UI) {
	for _, q := range []*huh.Select[int]{f.macQ, f.driveQ} {
		if q != nil && m.lay.w > 0 {
			q.WithWidth(min(m.lay.left, 100))
		}
	}
	f.fillPlan(m, false)
}

// driveName is "SanDisk Ultra, 62.0 GB".
func driveName(d engine.Drive) string {
	return fmt.Sprintf("%s, %.1f GB", d.Media, float64(d.Bytes)/1e9)
}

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
	s := k.String()
	switch f.stage {
	case stageMac:
		if s != "enter" {
			f.macQ.Update(k)
			return nil
		}
		if f.macs[f.mac].Kind == "other" {
			m.dialog.Push(dialog.NewTyped(dialog.Typed{Name: "model", Title: "Which Mac is it?", Label: "Model Identifier", Verb: "choose this Mac",
				Text: []string{"On that Mac, open the Apple menu, About This Mac, More Info, System Report. The first page shows the Model Identifier."},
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
		Text:  []string{"Everything on " + driveName(d) + " will be lost. The files are downloaded first; then the drive is erased."},
		Label: "Type " + d.ID + " to go on", Verb: "erase " + d.ID + " and make the installer",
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
		out = append([]key.Binding{dialog.Key("enter", "confirm the erase")}, out...)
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

// options are the first rows of the answers that can be chosen, from the top of the stage.
func (f *makeFlow) options(m *UI) []int {
	n := 0
	switch {
	case f.stage == stageMac:
		n = len(f.macs)
	case f.stage == stageDrive && f.driveQ != nil && f.scanErr == nil:
		for _, d := range f.drives {
			if d.Refusal == "" {
				n++
			}
		}
	}
	out := make([]int, n)
	for i := range out {
		out[i] = len(f.head(m)) + i*optionRows
	}
	return out
}

// rail is the five stages, joined, with what was chosen. A stage that is done is lit up to the next one.
func (f *makeFlow) rail(m *UI, w int) string {
	s, at := m.look.s, f.at(m.run)
	chosen := map[stage]string{stageMac: f.c.Mac.Model, stageDrive: f.c.Drive.ID}
	draw := func(answers bool, join int) string {
		var out strings.Builder
		for i, n := range stageNames {
			here := stage(i)
			if i > 0 {
				line, st := "─", s.Separator
				if here <= at {
					line, st = "━", s.Focus
				}
				if s.Glyphs.Tier < style.TierUnicode {
					line = "-"
				}
				out.WriteString(st.Render(" " + strings.Repeat(line, join) + " "))
			}
			mark, name := s.Mark(engine.Waiting), s.Muted
			switch {
			case here < at || at == stageDone:
				mark, name = s.Mark(engine.OK), s.Base
			case here == at && at == stageMake && m.run.done:
				mark, name = s.Mark(engine.Fail), s.Title
			case here == at:
				mark, name = s.Focus.Render(s.Glyphs.Here), s.Title
			}
			out.WriteString(mark + name.Render(" "+n))
			if c := chosen[here]; answers && here < at && c != "" {
				out.WriteString(s.Muted.Render(" " + c))
			}
		}
		return out.String()
	}
	for _, try := range []struct {
		answers bool
		join    int
	}{{true, 6}, {true, 3}, {false, 3}} {
		if row := draw(try.answers, try.join); lipgloss.Width(row) <= w {
			return row
		}
	}
	return draw(false, 1)
}

// view is the stage in H rows: the question at the left, and at the right the installer it is about.
func (f *makeFlow) view(m *UI, h int) []string {
	var left []string
	switch f.stage {
	case stageMac:
		left = append(f.head(m), f.macQ.View())
	case stageDrive:
		left = f.driveView(m)
	default:
		left = f.planView(m)
	}
	if m.lay.right == 0 {
		return left
	}
	layers := f.board.Layers()
	z := sizeStack(len(layers), m.lay.right, h)
	return beside(m.lay, strings.Split(strings.Join(left, "\n"), "\n"), f.stack.render(&m.look, layers, z, "", func(v work.LayerView) string {
		if n := f.bytes[v.ID]; n > 0 && f.stage == stagePlan {
			return engine.HumanSize(n)
		}
		return ""
	}))
}

// head is a question and what helps to answer it.
func (f *makeFlow) head(m *UI) []string {
	s := m.look.s
	ask, help := "Which Mac is the installer for?", "The Mac that will run macOS 27, not necessarily this one."
	if f.stage == stageDrive {
		ask, help = "Which USB drive?", "It will be erased. The disks inside this Mac are never listed."
	}
	out := []string{s.Title.Render(ask)}
	for _, t := range wrap(help, min(m.lay.left, prose)) {
		out = append(out, s.Muted.Render(t))
	}
	return append(out, "")
}

func (f *makeFlow) driveView(m *UI) []string {
	s, w := m.look.s, min(m.lay.left, prose)
	out := f.head(m)
	switch {
	case f.scanning && len(f.drives) == 0:
		return append(out, m.spin.View()+s.Base.Render(" Looking for drives"))
	case f.scanErr != nil:
		out = append(out, s.Error.Render(s.Glyphs.Cross+" The drives could not be read"))
		for _, t := range wrap(sentence(stopOf(f.scanErr).Why), w) {
			out = append(out, s.Base.Render(t))
		}
		return append(out, "", s.Base.Render("Unplug the drive, plug it in again and press r."))
	case f.driveQ == nil:
		out = append(out, s.Base.Render("Plug in a USB drive of 64 GB or more, then press r."))
	default:
		out = append(out, f.driveQ.View())
	}
	var refused [][]string
	for _, d := range f.drives {
		if d.Refusal != "" {
			refused = append(refused, []string{driveName(d), d.ID, d.Refusal})
		}
	}
	if len(refused) > 0 {
		out = append(out, "", s.Muted.Render("Cannot be used"))
		out = append(out, style.Grid(refused, w, s.Base.PaddingRight(3), s.Muted.PaddingRight(3), s.Base)...)
	}
	return out
}

func (f *makeFlow) planView(m *UI) []string {
	s, w := m.look.s, min(m.lay.left, prose)
	head := s.Title.Render("Make the installer on " + driveName(f.c.Drive))
	switch {
	case f.checking:
		return []string{head, "", m.spin.View() + s.Base.Render(" Checking this Mac and the drive")}
	case f.briefErr != nil:
		st := stopOf(f.briefErr)
		out := []string{head, "", s.Error.Render(s.Glyphs.Cross + " " + sentence(st.What))}
		for _, t := range wrap(sentence(st.Why), w) {
			out = append(out, s.Base.Render(t))
		}
		return append(out, steps(&m.look, st.Do, w)...)
	}
	act := f.action(m)
	if m.plan.TotalLineCount() > m.plan.Height() && lipgloss.Height(act) == 1 {
		act = spread(act, s.Muted.Render("↑↓ for the rest"), m.lay.left)
	}
	return []string{head, "", m.plan.View(), "", act}
}

// action is the one thing the plan asks for. Its edge runs from amber to red, as the question's does that comes next.
func (f *makeFlow) action(m *UI) string {
	s := m.look.s
	if !f.ready() {
		return s.Error.Render(s.Glyphs.Cross+" Not ready.") + s.Base.Render(" Solve the problem above, then press r.")
	}
	does := "Erase " + f.c.Drive.ID + " and make the installer"
	if m.lay.h < 30 {
		return s.Action.Render(" " + does + " ")
	}
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2)
	if !s.NoColor {
		amber, red := lipgloss.Color(s.Tokens.Warning), lipgloss.Color(s.Tokens.Error)
		st = st.BorderForegroundBlend(amber, red, amber).BorderBackground(lipgloss.Color(s.Tokens.BG))
	}
	return st.Render(s.Action.Render(" enter ") + s.Title.Render("  "+does))
}

// fillPlan lays the plan's text out for the window. TOP goes back to its start.
func (f *makeFlow) fillPlan(m *UI, top bool) {
	if f.brief == nil || m.lay.w <= 0 {
		return
	}
	text := f.planText(m, min(m.lay.left, prose))
	h := m.lay.h - 2 - 3 - lipgloss.Height(f.action(m)) // the rail and its blank row; the heading, two blank rows and the action
	m.plan.SetWidth(m.lay.left)
	m.plan.SetHeight(max(1, min(h, len(text))))
	m.plan.SetContentLines(text)
	if top {
		m.plan.GotoTop()
	}
}

func (f *makeFlow) planText(m *UI, w int) []string {
	s, b := m.look.s, f.brief
	var out []string
	bad, _ := problems(b.Checks)
	for _, c := range bad {
		for i, t := range wrap(sentence(c.Name)+": "+c.Detail+".", w-2) {
			mark := "  "
			if i == 0 {
				mark = s.Mark(c.State) + " "
			}
			out = append(out, mark+s.Base.Render(t))
		}
		if c.Fix != "" {
			for _, t := range wrap(sentence(c.Fix)+".", w-2) {
				out = append(out, "  "+s.Muted.Render(t))
			}
		}
	}
	if len(bad) > 0 {
		out = append(out, "")
	}
	download := fmt.Sprintf("%s in %d files, each checked", engine.HumanSize(b.Download), b.Files)
	switch b.Files {
	case 0:
		download = "nothing, every file is already on this Mac"
	case 1:
		download = engine.HumanSize(b.Download) + " in 1 file, checked"
	}
	carries := "the installation files"
	if f.c.Image != nil {
		carries = "the image " + f.c.Image.Name
	}
	facts := []engine.Row{{Label: "For", Value: b.Mac}, {Label: "Installs", Value: cmp.Or(b.MacOS, "macOS 27") + ", from " + carries},
		{Label: "Erases", Value: driveName(f.c.Drive) + " (" + f.c.Drive.ID + "), everything on it"}, {Label: "Downloads", Value: download},
		{Label: "Free space", Value: fmt.Sprintf("%s needed on this Mac, %s free", engine.HumanSize(b.Need), engine.HumanSize(b.Free))}}
	if b.Minutes > 0 {
		facts = append(facts, engine.Row{Label: "Time", Value: fmt.Sprintf("the download, then about %d minutes. You can leave it running with the lid open", b.Minutes)})
	}
	out = append(append(out, rows(s, facts, w)...), "")
	title, text := "Reduced security", strings.Join(strings.Fields(b.Statement), " ")
	if head, rest, ok := strings.Cut(text, ". "); ok && len(head) < 40 { // the statement starts with its own heading
		title, text = head, rest
	}
	on := s.OnSurface()
	lines := []string{on.Warning.Bold(true).Render(s.Glyphs.Warn + " " + title)}
	for _, t := range wrap(text, w-4) {
		lines = append(lines, on.Base.Render(t))
	}
	return append(out, s.Panel("", "", lines, w, 0)...)
}

// DriveRefused is the answer of an Installer whose drive may not be erased any more. WHY is engine.Recheck's reason.
func DriveRefused(disk, why string) error {
	return &work.Stop{What: "the drive " + disk + " may not be erased", Why: why, Left: "nothing was erased",
		Do: []string{"plug in the drive you want to use and choose it again"}, Err: errors.New(why)}
}
