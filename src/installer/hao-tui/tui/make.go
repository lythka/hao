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
	s := m.look.s
	if len(f.macs) > 0 {
		opts := make([]huh.Option[int], len(f.macs))
		for i, c := range f.macs {
			opts[i] = huh.NewOption(c.Label+s.Muted.Render("  "+macNote(c)), i)
		}
		f.macQ = question(m, "Which Mac will run macOS 27?", "", opts, &f.mac)
	}
	f.driveQ = nil
	var opts []huh.Option[int]
	for i, d := range f.drives {
		if d.Refusal == "" {
			opts = append(opts, huh.NewOption(d.Label(), i))
		}
	}
	if len(opts) > 0 {
		f.driveQ = question(m, driveAsk, f.driveNeeds(), opts, &f.drive)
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
	for _, q := range []*huh.Select[int]{f.macQ, f.driveQ} {
		if q != nil && m.lay.w > 0 {
			q.WithWidth(m.lay.left)
		}
	}
	f.fillPlan(m, false)
}

// driveName is "SanDisk Ultra 62.0 GB".
func driveName(d engine.Drive) string {
	return fmt.Sprintf("%s %.1f GB", d.Media, float64(d.Bytes)/1e9)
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
				mark, name = s.Mark(engine.Active), s.Title
			}
			out.WriteString(mark + name.Render(" "+n))
			if c := chosen[here]; answers && here < at && c != "" {
				out.WriteString(s.Muted.Render("  " + c))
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

// view is the stage in H rows: the question, and beside it what the chosen answer is.
func (f *makeFlow) view(m *UI, h int) []string {
	switch f.stage {
	case stageMac:
		return beside(m.lay, []string{f.macQ.View()}, f.macPanel(m), h)
	case stageDrive:
		return beside(m.lay, f.driveView(m), f.drivePanel(m), h)
	}
	return f.planView(m, h)
}

// surface is the look on a panel.
func surface(l *look) *look {
	on := *l
	on.s = l.s.OnSurface()
	return &on
}

// macPanel is the chosen Mac: which of its parts have drivers, or where its name is found.
func (f *makeFlow) macPanel(m *UI) []string {
	c, w, on := f.macs[f.mac], m.lay.about(), surface(&m.look)
	name, id, _ := strings.Cut(c.Label, " · ")
	if c.Kind == "other" {
		return m.look.s.Panel("Model Identifier", "", append([]string{""}, para("On the other Mac: "+whereModel, w-4, on.s.Base)...), w, 0)
	}
	parts := m.o.Installer.Drivers(c.Model)
	if len(parts) == 0 {
		return nil
	}
	return m.look.s.Panel(name, id, append([]string{"", on.s.Muted.Render("Drivers")}, drivers(on, parts, w-4)...), w, 0)
}

// whereModel is where a Mac says what it is.
const whereModel = "Apple menu, About This Mac, More Info, System Report."

// drivers is a row for each part of a Mac.
func drivers(l *look, parts []engine.Check, w int) []string {
	var out [][]string
	for _, c := range parts {
		out = append(out, []string{l.s.Mark(c.State), c.Name, c.Detail})
	}
	return style.Grid(out, w, lipgloss.NewStyle().Width(2), l.s.Base.Width(12), l.s.Muted)
}

func (f *makeFlow) downloads(on *look, w int) []string {
	var total int64
	for _, n := range f.offer.Sources {
		total += n
	}
	return append([]string{spread(on.s.Muted.Render("Downloads"), on.s.Base.Render(engine.HumanSize(total)), w)}, downloads(on, f.offer.Sources, w)...)
}

func (f *makeFlow) driveView(m *UI) []string {
	s, w := m.look.s, m.lay.left
	head := []string{s.Title.Render(driveAsk), s.Muted.Render(f.driveNeeds())}
	var out []string
	switch {
	case f.scanning && len(f.drives) == 0:
		return append(head, "", m.spin.View()+s.Base.Render(" Looking for drives"))
	case f.scanErr != nil:
		out = append(head, "", s.Error.Render(s.Glyphs.Cross+" The drives could not be read"))
		for _, t := range wrap(sentence(stopOf(f.scanErr).Why), min(w, prose)) {
			out = append(out, s.Base.Render(t))
		}
		return append(out, "", s.Base.Render("Unplug the drive, plug it in again and press r."))
	case f.driveQ == nil:
		out = append(head, "", s.Base.Render("Plug one in, then press r."))
	default:
		out = []string{f.driveQ.View()}
	}
	var refused [][]string
	for _, d := range f.drives {
		if d.Refusal != "" {
			refused = append(refused, []string{s.Mark(engine.Fail), d.Label(), d.Refusal})
		}
	}
	if len(refused) > 0 {
		out = append(out, "", s.Muted.Render("Cannot be used"))
		out = append(out, style.Grid(refused, w, lipgloss.NewStyle().Width(2), s.Base.PaddingRight(3), s.Muted)...)
	}
	return out
}

// drivePanel is the chosen drive, and how much of it the installer needs.
func (f *makeFlow) drivePanel(m *UI) []string {
	if f.driveQ == nil || f.scanErr != nil || f.drive >= len(f.drives) {
		return nil
	}
	d, w, on := f.drives[f.drive], m.lay.about(), surface(&m.look)
	need := min(1, float64(f.offer.Minimum)/float64(max(1, d.Bytes)))
	return m.look.s.Panel(d.ID, d.Media, []string{"", gauge(on, w-4, need), on.s.Muted.Render("The installer needs " + amount(f.offer.Minimum, d.Bytes))}, w, 0)
}

func (f *makeFlow) planView(m *UI, h int) []string {
	s, w := m.look.s, m.lay.left
	switch {
	case f.checking:
		return []string{m.spin.View() + s.Base.Render(" Checking this Mac and the drive")}
	case f.briefErr != nil:
		st := stopOf(f.briefErr)
		on := surface(&m.look)
		body := []string{on.s.Error.Render(s.Glyphs.Cross + " " + sentence(st.What))}
		for _, t := range wrap(sentence(st.Why)+".", min(w-4, prose)) {
			body = append(body, on.s.Base.Render(t))
		}
		return s.Panel("", "", append(body, steps(on, st.Do, min(w-4, prose))...), w, 0)
	}
	title, more := "", ""
	if m.plan.TotalLineCount() > m.plan.Height() {
		title, more = "Plan", "↑↓ for the rest"
	}
	out := append(s.Panel(title, more, strings.Split(m.plan.View(), "\n"), w, 0), "", f.action(m))
	on, aw := surface(&m.look), m.lay.about()
	return beside(m.lay, out, s.Panel("", "", f.downloads(on, aw-4), aw, 0), h)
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

// fillPlan lays the plan's text out for the window. TOP goes back to its start.
func (f *makeFlow) fillPlan(m *UI, top bool) {
	if f.brief == nil || m.lay.w <= 0 {
		return
	}
	text := f.planText(m, m.lay.left-4)
	h := m.lay.h - 2 - 2 - 1 - lipgloss.Height(f.action(m)) // the rail and its blank row, the panel's edges, a blank row and the action
	if len(text) > h {
		h-- // a row that says there is more
	}
	m.plan.SetWidth(m.lay.left - 4)
	m.plan.SetHeight(max(1, min(h, len(text))))
	m.plan.SetContentLines(text)
	if top {
		m.plan.GotoTop()
	}
}

func (f *makeFlow) planText(m *UI, w int) []string {
	on, b := surface(&m.look), f.brief
	s := on.s
	var out []string
	bad, _ := problems(b.Checks)
	for _, c := range bad {
		for i, t := range wrap(sentence(c.Name)+": "+strings.TrimSuffix(c.Detail, ".")+".", min(w, prose)-2) {
			mark := "  "
			if i == 0 {
				mark = s.Mark(c.State) + " "
			}
			out = append(out, mark+s.Base.Render(t))
		}
		if c.Fix != "" {
			for _, t := range wrap(sentence(c.Fix)+".", min(w, prose)-2) {
				out = append(out, "  "+s.Muted.Render(t))
			}
		}
	}
	if len(bad) > 0 {
		out = append(out, "")
	}
	macos := strings.TrimPrefix(cmp.Or(b.MacOS, "macOS 27"), "macOS ")
	if f.c.Image != nil {
		macos += ", the image " + f.c.Image.Name
	}
	download := fmt.Sprintf("%s, %d files", engine.HumanSize(b.Download), b.Files)
	switch b.Files {
	case 0:
		download = "nothing, every file is here"
	case 1:
		download = engine.HumanSize(b.Download) + ", 1 file"
	}
	facts := []engine.Row{{Label: "For", Value: b.Mac}}
	if d := m.o.Installer.Drivers(f.c.Mac.Model); len(d) > 0 {
		facts = append(facts, engine.Row{Label: "Drivers", Value: driverWords(d)})
	}
	facts = append(facts, engine.Row{Label: "macOS", Value: macos}, engine.Row{Label: "Drive", Value: f.c.Drive.Label() + ", erased"},
		engine.Row{Label: "Download", Value: download}, engine.Row{Label: "Space", Value: "needs " + amount(b.Need, b.Free) + " free"})
	if b.Minutes > 0 {
		facts = append(facts, engine.Row{Label: "Time", Value: fmt.Sprintf("the download, then about %d minutes; keep the lid open", b.Minutes)})
	}
	out = append(append(out, rows(s, facts, w)...), "")
	title, text := "Reduced security", strings.Join(strings.Fields(b.Statement), " ")
	if head, rest, ok := strings.Cut(text, ". "); ok && len(head) < 40 { // the statement starts with its own heading
		title, text = head, rest
	}
	out = append(out, s.Mark(engine.Warn)+s.Title.Render(" "+title))
	for _, t := range wrap(text, min(w, prose)) {
		out = append(out, s.Base.Render(t))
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
