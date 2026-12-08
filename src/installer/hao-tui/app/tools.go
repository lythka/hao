package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Tools is the rest of the hao CLI as one screen: a list of commands (a Bubbles list with descriptions and a
// filter) and, beside it, the real hao running with --log json, its events in a table as they arrive.
type Tools struct {
	list  list.Model
	run   *HaoRun
	every bool // every event as it came, not the summary by check
}

// tool is one hao command. exec hands the terminal to a program (an editor) instead of streaming events.
type tool struct {
	title, desc string
	args        func(c *Ctx) []string
	exec        func(c *Ctx) *exec.Cmd
}

func (t tool) Title() string       { return t.title }
func (t tool) Description() string { return t.desc }
func (t tool) FilterValue() string { return t.title + " " + t.desc }

func NewTools() *Tools { return &Tools{} }

func (t *Tools) Title() string   { return "Tools" }
func (t *Tools) Typing() bool    { return t.list.SettingFilter() }
func (t *Tools) Animating() bool { return t.run.Running() }

func (t *Tools) tools() []list.Item {
	return []list.Item{
		tool{title: "Status", desc: "release, SIP, install, caches",
			args: func(*Ctx) []string { return []string{"status"} }},
		tool{title: "Verify the release", desc: "each file against SHA256SUMS",
			args: func(c *Ctx) []string { return append([]string{"verify-release"}, filepath.Dir(c.ReleasePath)) }},
		tool{title: "Report for an issue", desc: "a redacted file for GitHub",
			args: func(c *Ctx) []string {
				home, _ := os.UserHomeDir()
				return []string{"report", "--output", filepath.Join(home, "hao-report-"+c.Now().Format("20060102")+".txt")}
			}},
		tool{title: "Python doctor", desc: "the CLI's own checks",
			args: func(*Ctx) []string { return []string{"doctor"} }},
		tool{title: "Edit the app's settings", desc: "tui.json in $EDITOR",
			exec: func(c *Ctx) *exec.Cmd {
				ed := os.Getenv("EDITOR")
				if ed == "" {
					ed = "vi"
				}
				return exec.Command(ed, PrefsPath())
			}},
	}
}

func (t *Tools) Init(c *Ctx) tea.Cmd {
	d := list.NewDefaultDelegate()
	t.list = list.New(t.tools(), d, 36, 20)
	t.list.SetShowTitle(false)
	t.list.SetShowHelp(false)
	t.list.SetShowStatusBar(false)
	t.list.DisableQuitKeybindings()
	t.Restyle(c)
	return nil
}

// Restyle maps the list's row styles onto the theme: no side stripe, the selected title in the accent.
func (t *Tools) Restyle(c *Ctx) {
	s := c.S
	d := list.NewDefaultDelegate()
	st := list.NewDefaultItemStyles(true)
	st.NormalTitle = s.Base.PaddingLeft(2)
	st.NormalDesc = s.Muted.PaddingLeft(2)
	st.SelectedTitle = s.Title.Foreground(lipgloss.Color(c.Theme.Tokens.Accent)).PaddingLeft(2)
	st.SelectedDesc = s.Base.PaddingLeft(2)
	st.DimmedTitle, st.DimmedDesc = s.Muted.PaddingLeft(2), s.Muted.PaddingLeft(2)
	st.FilterMatch = s.Key.Underline(true)
	d.Styles = st
	t.list.SetDelegate(d)
	styleList(c, &t.list)
}

func (t *Tools) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	if mine, cmd := t.run.Update(msg); mine {
		return cmd
	}
	switch msg := msg.(type) {
	case editedMsg:
		if msg.err != nil {
			return Toast("warn", "the editor stopped: "+msg.err.Error())
		}
		return Toast("ok", "settings file closed; the app reads it next time")
	case tea.KeyPressMsg:
		if t.list.SettingFilter() {
			break
		}
		switch msg.String() {
		case "enter":
			it, ok := t.list.SelectedItem().(tool)
			if !ok {
				return nil
			}
			if it.exec != nil {
				return tea.ExecProcess(it.exec(c), func(err error) tea.Msg { return editedMsg{err} })
			}
			t.run.Stop()
			var cmd tea.Cmd
			t.run, cmd = c.RunHao(it.args(c)...)
			return cmd
		case "v":
			t.every = !t.every
			return nil
		case "x":
			if t.run.Running() {
				t.run.Stop()
				return Toast("ok", "stopped")
			}
		case "c":
			if t.run != nil {
				return tea.Batch(tea.SetClipboard(c.Hao.Line(t.run.Args...)), Toast("ok", "copied: "+c.Hao.Line(t.run.Args...)))
			}
		case "pgup":
			if t.run != nil {
				t.run.Scroll += 10
			}
			return nil
		case "pgdown":
			if t.run != nil {
				t.run.Scroll = max(0, t.run.Scroll-10)
			}
			return nil
		}
	case tea.MouseWheelMsg:
		if t.run != nil {
			if msg.Mouse().Button == tea.MouseWheelUp {
				t.run.Scroll++
			} else {
				t.run.Scroll = max(0, t.run.Scroll-1)
			}
		}
		return nil
	}
	var cmd tea.Cmd
	t.list, cmd = t.list.Update(msg)
	return cmd
}

type editedMsg struct{ err error }

func (t *Tools) Hints(c *Ctx) []style.Hint {
	h := []style.Hint{{Keys: "↑↓", Action: "choose"}, {Keys: "enter", Action: "run", Weight: 1}, {Keys: "/", Action: "filter", Weight: 3}}
	if t.run.Running() {
		h = append(h, style.Hint{Keys: "x", Action: "stop", Weight: 2})
	} else if t.run != nil {
		h = append(h, style.Hint{Keys: "c", Action: "copy the command", Weight: 2}, style.Hint{Keys: "pgup", Action: "scroll", Weight: 4})
		if t.run.Grouped() {
			label := "every row"
			if t.every {
				label = "summary"
			}
			h = append(h, style.Hint{Keys: "v", Action: label, Weight: 3})
		}
	}
	return h
}

func (t *Tools) View(c *Ctx, w, h int) []string {
	s := c.S
	lw := min(40, w/3)
	t.list.SetSize(lw, h-2)
	left := GroundLines(c, t.list.View(), lw, h-2, c.Theme.Tokens.BG)
	left = append([]string{s.Title.Render("hao commands"), ""}, left...)
	rw := w - lw - 3
	return Columns(c, 3, []int{lw, rw}, left, t.output(c, rw, h))
}

// output is the run: the command line, run.end's card, and the events (status's fields as a two-column table).
func (t *Tools) output(c *Ctx, w, h int) []string {
	s := c.S
	if t.run == nil {
		lines := []string{s.Title.Render("The hao CLI, live"), ""}
		lines = append(lines, wrap("Each command runs the real hao with --log json and shows its events as they arrive. "+
			"Nothing here erases or writes a drive.", min(w, 76), s.Base)...)
		if !c.HaveHao {
			lines = append(lines, "", glyph(s, engine.Warn)+s.Base.Render(" hao is not here: run the app from a hao checkout, or install hao"))
		}
		return lines
	}
	p := c.On()
	ps := p.S
	head := ps.Key.Render(shortLine(c, t.run.Args))
	if c.Demo && t.run.Args[0] != "explain" {
		head += ps.Muted.Render("   recorded hao output (demo)")
	}
	body := t.run.Card(p, w-4)
	if t.run.Grouped() && t.run.End != nil { // the verdict as counts, hao's own sentence under it
		ok, skip, warn, fail := t.run.Counts()
		count := func(n int, state engine.State, word string) string {
			if n == 0 && state != engine.Fail {
				return ""
			}
			st := ps.Title
			if n == 0 {
				st, state = ps.Muted, engine.OK
			}
			return glyph(ps, state) + st.Render(fmt.Sprintf(" %d %s", n, word)) + ps.Base.Render("     ")
		}
		body = []string{count(ok, engine.OK, "passed") + count(warn, engine.Warn, "to note") + count(skip, engine.Skip, "not checked") + count(fail, engine.Fail, "failed")}
	}
	body = append(body, "")
	room := max(1, h-len(body)-6)
	switch st := statusEv(t.run); {
	case st != nil:
		body = append(body, st.fields(p, w-4)...)
	case t.run.Grouped() && !t.every:
		sum := t.run.Summary(p, w-4, c.Theme.Tokens.Surface)
		body = append(body, sum[min(t.run.Scroll, max(0, len(sum)-room)):]...)
	default:
		body = append(body, t.run.Rows(p, w-4, room, c.Theme.Tokens.Surface)...)
	}
	return Panel(c, "", "", append([]string{head, ""}, body...), w, h)
}

type statusFields struct{ rows [][]string }

// statusEv is hao status's one event, as label and value rows.
func statusEv(r *HaoRun) *statusFields {
	for _, e := range r.Evs {
		if e.Name() == "status" {
			var rows [][]string
			for _, k := range []string{"hao", "where", "macos", "mac", "sip", "boot_args", "installed", "live_patches", "aot", "update", "last_stop", "logs"} {
				if v := e.Str(k); v != "" {
					rows = append(rows, []string{strings.ReplaceAll(k, "_", " "), v})
				}
			}
			return &statusFields{rows}
		}
	}
	return nil
}

func (f *statusFields) fields(c *Ctx, w int) []string {
	s := c.S
	lines := Grid(f.rows, w, s.Muted.Width(14), s.Base)
	return strings.Split(s.Ground(strings.Join(lines, "\n"), w, len(lines), c.Theme.Tokens.Surface), "\n")
}

// shortLine is the command as shown: a long path keeps its last two parts.
func shortLine(c *Ctx, args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		a = engine.Tilde(a)
		if parts := strings.Split(a, "/"); len(parts) > 3 {
			a = "…/" + strings.Join(parts[len(parts)-2:], "/")
		}
		out[i] = a
	}
	return c.Hao.Line(out...)
}
