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
		f.macQ = question(s, opts, &f.mac)
	}
	f.driveQ = nil
	var opts []huh.Option[int]
	for i, d := range f.drives {
		if d.Refusal == "" {
			opts = append(opts, huh.NewOption(driveName(d)+s.Muted.Render("  "+d.ID), i))
		}
	}
	if len(opts) > 0 {
		f.driveQ = question(s, opts, &f.drive)
	}
	f.resize(m)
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
		t.Focused.SelectedOption = t.Focused.SelectedOption.Bold(true)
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
		return "not tested"
	}
	return c.Note
}

func (f *makeFlow) resize(m *UI) {
	for _, q := range []*huh.Select[int]{f.macQ, f.driveQ} {
		if q != nil && m.lay.w > 0 {
			q.WithWidth(min(m.lay.w, 100))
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

// rail is the five stages, with a mark on those that are done and on the one the person is at.
func (f *makeFlow) rail(m *UI) string {
	s, at := m.look.s, f.at(m.run)
	var out []string
	for i, n := range stageNames {
		switch {
		case stage(i) < at || at == stageDone:
			out = append(out, s.Success.Render(s.Glyphs.Check)+s.Muted.Render(" "+n))
		case stage(i) == at && at == stageMake && m.run.done:
			out = append(out, s.Error.Render(s.Glyphs.Cross)+s.Title.Render(" "+n))
		case stage(i) == at:
			out = append(out, s.Focus.Render(s.Glyphs.Expand)+s.Title.Render(" "+n))
		default:
			out = append(out, s.Muted.Render("  "+n))
		}
	}
	return strings.Join(out, "    ")
}

func (f *makeFlow) view(m *UI, w, h int) []string {
	s := m.look.s
	switch f.stage {
	case stageMac:
		out := []string{s.Title.Render("Which Mac is the installer for?"),
			s.Muted.Render("The Mac that will run macOS 27. It does not have to be this one."), ""}
		return append(out, f.macQ.View())
	case stageDrive:
		return f.driveView(m, w)
	}
	return f.planView(m, w, h)
}

func (f *makeFlow) driveView(m *UI, w int) []string {
	s := m.look.s
	out := []string{s.Title.Render("Which USB drive?"), s.Muted.Render("It will be erased. The disks inside this Mac are never listed."), ""}
	switch {
	case f.scanning && len(f.drives) == 0:
		return append(out, m.spin.View()+s.Base.Render(" Looking for drives"))
	case f.scanErr != nil:
		out = append(out, s.Error.Render(s.Glyphs.Cross+" The drives could not be read"))
		for _, t := range wrap(sentence(stopOf(f.scanErr).Why), min(w, 76)) {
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
		out = append(out, columns(refused, min(w, 100), s.Base, s.Muted, s.Base)...)
	}
	return out
}

func (f *makeFlow) planView(m *UI, w, h int) []string {
	s := m.look.s
	head := s.Title.Render("Make the installer on " + driveName(f.c.Drive))
	switch {
	case f.checking:
		return []string{head, "", m.spin.View() + s.Base.Render(" Checking this Mac and the drive")}
	case f.briefErr != nil:
		st := stopOf(f.briefErr)
		out := []string{head, "", s.Error.Render(s.Glyphs.Cross + " " + sentence(st.What))}
		for _, t := range wrap(sentence(st.Why), min(w, 76)) {
			out = append(out, s.Base.Render(t))
		}
		return append(out, steps(&m.look, st.Do, min(w, 76))...)
	}
	act := s.Action.Render(" Erase " + f.c.Drive.ID + " and make the installer ")
	if !f.ready() {
		act = s.Error.Render(s.Glyphs.Cross+" Not ready.") + s.Base.Render(" Solve the problem above, then press r.")
	}
	more := ""
	if m.plan.TotalLineCount() > m.plan.Height() {
		more = s.Muted.Render("↑↓ for the rest")
	}
	return []string{head, m.plan.View(), spread(act, more, w)}
}

// fillPlan lays the plan's text out for the window. TOP goes back to its start.
func (f *makeFlow) fillPlan(m *UI, top bool) {
	if f.brief == nil || m.lay.w <= 0 {
		return
	}
	rows := f.planText(m, m.lay.w)
	h := m.lay.h - 2 - 2 // the rail and its blank row; the heading and the action
	m.plan.SetWidth(m.lay.w)
	m.plan.SetHeight(max(1, min(h, len(rows))))
	m.plan.SetContentLines(rows)
	if top {
		m.plan.GotoTop()
	}
}

func (f *makeFlow) planText(m *UI, w int) []string {
	s, b := m.look.s, f.brief
	tw := min(w, 76)
	var out []string
	gap := func() {
		if m.lay.h >= 26 {
			out = append(out, "")
		}
	}
	gap()
	bad, _ := problems(b.Checks)
	for _, c := range bad {
		for i, t := range wrap(sentence(c.Name)+": "+c.Detail+".", tw-2) {
			mark := "  "
			if i == 0 {
				mark = s.Mark(c.State) + " "
			}
			out = append(out, mark+s.Base.Render(t))
		}
		if c.Fix != "" {
			for _, t := range wrap(sentence(c.Fix)+".", tw-2) {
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
	rows := [][]string{{"For", b.Mac}, {"Installs", cmp.Or(b.MacOS, "macOS 27") + ", from " + carries}, {"Erases", driveName(f.c.Drive) + " (" + f.c.Drive.ID + "), everything on it"},
		{"Downloads", download}, {"Free space", fmt.Sprintf("%s needed on this Mac, %s free", engine.HumanSize(b.Need), engine.HumanSize(b.Free))}}
	if b.Minutes > 0 {
		rows = append(rows, []string{"Time", fmt.Sprintf("the download, then about %d minutes", b.Minutes)})
	}
	out = append(out, facts(s, rows, tw)...)
	out = append(out, "")
	if m.lay.h >= 26 {
		out = append(out, s.Title.Render("What happens"))
		out = append(out, steps(&m.look, []string{"You type the drive's name and your password.", "hao downloads the files and checks them.",
			"hao erases the drive, makes the installer and reads it back to check it."}, tw)...)
		out = append(out, s.Base.Render("You can leave it running. Keep the lid open and the drive plugged in."))
		out = append(out, "")
	}
	text := strings.Join(strings.Fields(b.Statement), " ")
	if title, rest, ok := strings.Cut(text, ". "); ok && len(title) < 40 { // the statement starts with its own heading
		out = append(out, s.Warning.Bold(true).Render(title))
		text = rest
	}
	for _, t := range wrap(text, tw) {
		out = append(out, s.Base.Render(t))
	}
	return append(out, "")
}

// DriveRefused is the answer of an Installer whose drive may not be erased any more. WHY is engine.Recheck's reason.
func DriveRefused(disk, why string) error {
	return &work.Stop{What: "the drive " + disk + " may not be erased", Why: why, Left: "nothing was erased",
		Do: []string{"plug in the drive you want to use and choose it again"}, Err: errors.New(why)}
}
