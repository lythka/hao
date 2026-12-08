package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// HaoRun is one run of the Python hao inside the app: its events as they arrive, drawn as a Lip Gloss table, and
// the run.end card. Any hao command fits, because they all speak --log json.
type HaoRun struct {
	ID      int
	Args    []string
	Evs     []engine.Ev
	End     engine.Ev // hao's run.end, nil while running
	Started time.Time
	cancel  context.CancelFunc
	Scroll  int // rows above the bottom, 0 follows
	// Hide leaves events out of the rows that the screen shows another way (a build's steps and layers).
	Hide func(engine.Ev) bool
}

type (
	haoEvMsg struct {
		id int
		ev engine.Ev
		ch <-chan engine.Ev
	}
	haoDoneMsg struct{ id int }
)

var runIDs int

// RunHao starts `hao ARGS...` and returns the run and the command that delivers its first event.
func (c *Ctx) RunHao(args ...string) (*HaoRun, tea.Cmd) {
	runIDs++
	ctx, cancel := context.WithCancel(context.Background())
	r := &HaoRun{ID: runIDs, Args: args, Started: c.Now(), cancel: cancel}
	if !c.HaveHao {
		r.End = engine.Ev{"ev": "run.end", "ok": false, "what": "hao is not here",
			"options": []any{"run the app from a hao checkout, or put hao on the PATH (the install line on the release page)"}}
		return r, nil
	}
	return r, waitEv(r.ID, c.Hao.Stream(ctx, args...))
}

func waitEv(id int, ch <-chan engine.Ev) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return haoDoneMsg{id}
		}
		return haoEvMsg{id, ev, ch}
	}
}

// Running reports events still to come.
func (r *HaoRun) Running() bool { return r != nil && r.End == nil }

// Stop cancels the run (hao is sent SIGKILL by the context; it writes nothing that is not already safe).
func (r *HaoRun) Stop() {
	if r != nil && r.cancel != nil {
		r.cancel()
	}
}

// Update takes this run's events; it reports whether the message was its own.
func (r *HaoRun) Update(msg tea.Msg) (bool, tea.Cmd) {
	switch msg := msg.(type) {
	case haoEvMsg:
		if r == nil || msg.id != r.ID {
			return false, nil
		}
		if msg.ev.Name() == "run.end" {
			r.End = msg.ev
		} else {
			r.Evs = append(r.Evs, msg.ev)
		}
		return true, waitEv(r.ID, msg.ch)
	case haoDoneMsg:
		if r == nil || msg.id != r.ID {
			return false, nil
		}
		if r.End == nil {
			r.End = engine.Ev{"ev": "run.end", "ok": false, "what": "hao stopped without saying why"}
		}
		return true, nil
	}
	return false, nil
}

// Rows is the events as a Lip Gloss table: the verdict mark, the check's name when it has one, the text. The
// newest rows show while it runs; Scroll moves back.
func (r *HaoRun) Rows(c *Ctx, w, h int, bg string) []string {
	s := c.S
	if bg == c.Theme.Tokens.Surface {
		s = s.OnSurface()
	}
	var rows [][]string
	var marks []engine.State
	for _, e := range r.Evs {
		if e.Name() == "text" && strings.TrimSpace(e.Str("text")) == "" {
			continue
		}
		if r.Hide != nil && r.Hide(e) {
			continue
		}
		name := e.Str("name")
		text := e.Line()
		for _, p := range []string{"PASS", "SKIP", "FAIL", "WARN"} { // hao prefixes its own verdict and name
			text = strings.TrimSpace(strings.TrimPrefix(text, p))
		}
		text = strings.TrimSpace(strings.TrimPrefix(text, name))
		rows = append(rows, []string{"", name, text})
		marks = append(marks, e.State())
	}
	if h <= 0 || len(rows) == 0 {
		return nil
	}
	named := false
	for _, r := range rows {
		named = named || r[1] != ""
	}
	if !named { // no check names: the text takes the column
		for i := range rows {
			rows[i] = []string{"", rows[i][2]}
		}
	}
	first := max(0, len(rows)-h-r.Scroll)
	t := table.New().Border(lipgloss.HiddenBorder()).BorderTop(false).BorderBottom(false).BorderLeft(false).
		BorderRight(false).BorderHeader(false).BorderColumn(false).Width(w).Wrap(false).
		Rows(rows[first:min(len(rows), first+h)]...).
		StyleFunc(func(row, col int) lipgloss.Style {
			switch col {
			case 0:
				return lipgloss.NewStyle().Width(2)
			case 1:
				if named {
					return s.Muted.PaddingRight(2)
				}
			}
			return s.Base
		})
	out := strings.Split(t.Render(), "\n")
	for i := range out { // the mark column carries the verdict glyph, styled on its own ground
		if j := first + i; j < len(marks) && i < len(out) {
			out[i] = glyph(s, markState(marks[j])) + strings.TrimPrefix(out[i], " ")
		}
	}
	return strings.Split(s.Ground(strings.Join(out, "\n"), w, len(out), bg), "\n")
}

// markState is a row's mark: hao's plain news (no verdict) is information.
func markState(st engine.State) engine.State {
	if st == engine.Waiting {
		return engine.Info
	}
	return st
}

// Card is the running command, or run.end as the one outcome card (style.Styles.Card).
func (r *HaoRun) Card(c *Ctx, w int) []string {
	if r.End == nil {
		args := make([]string, len(r.Args))
		for i, a := range r.Args {
			args[i] = engine.Tilde(a)
		}
		return []string{c.Spinner() + c.S.Base.Render(fmt.Sprintf(" hao %s · %s", strings.Join(args, " "), clockSince(c, r.Started)))}
	}
	return c.S.Card(engine.OutcomeOf(r.End), w)
}

func clockSince(c *Ctx, t time.Time) string { return c.Now().Sub(t).Round(time.Second).String() }

// Summary is the run grouped by check, the way a person reads it: one row per check name with its verdict, a long
// group (every file) as a count with only what did not pass under it, repeated lines once, and hao's notes (events
// with no check name) wrapped below. Text wraps; nothing is cut.
func (r *HaoRun) Summary(c *Ctx, w int, bg string) []string {
	s := c.S
	if bg == c.Theme.Tokens.Surface {
		s = s.OnSurface()
	}
	type group struct {
		name  string
		evs   []engine.Ev
		worst engine.State
	}
	rank := map[engine.State]int{engine.Fail: 4, engine.Warn: 3, engine.Skip: 2, engine.OK: 1}
	var groups []*group
	byName := map[string]*group{}
	var notes []engine.Ev
	for _, e := range r.Evs {
		name := e.Str("name")
		if name == "" {
			if e.Name() != "run.start" && strings.TrimSpace(e.Line()) != "" {
				notes = append(notes, e)
			}
			continue
		}
		g := byName[name]
		if g == nil {
			g = &group{name: name}
			byName[name] = g
			groups = append(groups, g)
		}
		g.evs = append(g.evs, e)
		if rank[e.State()] > rank[g.worst] {
			g.worst = e.State()
		}
	}
	text := func(e engine.Ev) string {
		t := e.Line()
		for _, p := range []string{"PASS", "SKIP", "FAIL", "WARN"} {
			t = strings.TrimSpace(strings.TrimPrefix(t, p))
		}
		t = strings.TrimSpace(strings.TrimPrefix(t, e.Str("name")))
		if f := e.Str("file"); f != "" {
			t = strings.TrimPrefix(t, f+": ")
		}
		return t
	}
	nameW := 0
	for _, g := range groups {
		nameW = max(nameW, ansi.StringWidth(g.name))
	}
	cellW := max(10, w-2-nameW-3)
	cell := func(t string, indent int) string { // wrapped to the column, continuation lines under the text
		return strings.ReplaceAll(ansi.Wordwrap(t, cellW-indent, ""), "\n", "\n"+strings.Repeat(" ", indent))
	}
	var rows [][]string
	for _, g := range groups {
		var passed []engine.Ev
		var other []engine.Ev
		for _, e := range g.evs {
			if e.State() == engine.OK {
				passed = append(passed, e)
			} else {
				other = append(other, e)
			}
		}
		head := ""
		switch {
		case len(passed) > 2 && passed[0].Str("file") != "":
			head = fmt.Sprintf("%d files match", len(passed))
		case len(passed) > 2:
			head = fmt.Sprintf("%d passed", len(passed))
		case len(passed) > 0:
			head = text(passed[0])
			passed = passed[1:]
		}
		seen := map[string]int{}
		files := map[string][]string{}
		var lines []engine.Ev
		for _, e := range append(passed[:0:0], other...) {
			if f := e.Str("file"); f != "" {
				files[text(e)] = append(files[text(e)], f)
			}
			if seen[text(e)]++; seen[text(e)] == 1 {
				lines = append(lines, e)
			}
		}
		about := func(e engine.Ev) string { // "… · SHA256SUMS, release.json" when one note covers several files
			if fs := files[text(e)]; len(fs) > 1 {
				return text(e) + " (" + strings.Join(fs, ", ") + ")"
			}
			return text(e)
		}
		if head == "" && len(lines) > 0 {
			head, lines = about(lines[0]), lines[1:]
		}
		mark := glyph(s, markState(g.worst)) // the head row's verdict: a group that passed shows ✓, its notes under it
		if len(other) < len(g.evs) {
			mark = glyph(s, engine.OK)
		}
		rows = append(rows, []string{mark, g.name, s.Base.Render(cell(head, 0))})
		if strip := r.fileStrip(c, s, g.evs); strip != "" {
			cells, legend, _ := strings.Cut(strip, "\n") // the cells break anywhere, the legend between entries
			rows = append(rows, []string{"", "", ansi.Hardwrap(cells, cellW, false) + "\n" + ansi.Wordwrap(legend, cellW, "")})
		}
		for _, e := range lines {
			rows = append(rows, []string{"", "", glyph(s, markState(e.State())) + s.Base.Render(" "+cell(about(e), 2))})
		}
	}
	// Rows are wrapped already: the mark and name on a row's first line, its continuation lines under the text.
	var out []string
	gutter := s.Base.Render(strings.Repeat(" ", 2+nameW+3))
	for _, r := range rows {
		for i, l := range strings.Split(r[2], "\n") {
			if i == 0 && r[1] != "" {
				out = append(out, r[0]+s.Base.Render(" ")+s.Title.Render(r[1])+s.Base.Render(strings.Repeat(" ", nameW+3-ansi.StringWidth(r[1])))+l)
			} else {
				out = append(out, gutter+l)
			}
		}
	}
	for _, e := range notes {
		st := markState(e.State())
		if st == engine.Fail {
			st = engine.Warn
		}
		lines := wrap(text(e), w-2, s.Base)
		out = append(out, "", glyph(s, st)+s.Base.Render(" ")+lines[0])
		for _, l := range lines[1:] {
			out = append(out, s.Base.Render("  ")+l)
		}
	}
	return strings.Split(s.Ground(strings.Join(out, "\n"), w, len(out), bg), "\n")
}

// Grouped reports whether the run's events carry check names (a summary reads better than the rows).
func (r *HaoRun) Grouped() bool {
	for _, e := range r.Evs {
		if e.Str("name") != "" {
			return true
		}
	}
	return false
}

// fileStrip is one cell per checked file in its source's colour (Apple, Tahoe, OCLP, hao, tools, as everywhere in
// the app), so forty files read at a glance; a file not checked is an empty cell. "" for a short group.
func (r *HaoRun) fileStrip(c *Ctx, s style.Styles, evs []engine.Ev) string {
	origin := map[string]int{}
	if c.Release != nil {
		for _, d := range c.Release.Downloads {
			origin[d.Name] = engine.OriginOf(d.Row)
		}
	}
	var b strings.Builder
	n := 0
	per := [5]int{}
	for _, e := range evs {
		f := e.Str("file")
		if f == "" {
			continue
		}
		n++
		o, ok := origin[f]
		if !ok {
			o = engine.OriginHao // hao's own files: hao, its tar, the release's sums
		}
		if e.State() == engine.OK {
			per[o]++
			b.WriteString(ink(c, originColor(c, o)).Background(lipgloss.Color(s.Tokens.BG)).Render("■"))
		} else {
			b.WriteString(s.Muted.Render("□"))
		}
	}
	if n < 8 {
		return ""
	}
	legend := ""
	for o, k := range per {
		if k > 0 {
			legend += ink(c, originColor(c, o)).Background(lipgloss.Color(s.Tokens.BG)).Render("■") +
				s.Muted.Render(string(lipgloss.NBSP)+engine.OriginNames[o]+string(lipgloss.NBSP)+fmt.Sprint(k)+"   ")
		}
	}
	return b.String() + "\n" + legend
}

// Counts is the verdicts of a grouped run: passed, not checked, warnings and failures.
func (r *HaoRun) Counts() (ok, skip, warn, fail int) {
	for _, e := range r.Evs {
		if e.Str("name") == "" {
			continue
		}
		switch e.State() {
		case engine.OK:
			ok++
		case engine.Skip:
			skip++
		case engine.Warn:
			warn++
		case engine.Fail:
			fail++
		}
	}
	return
}
