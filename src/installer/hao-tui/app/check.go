package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Check is hao doctor as a screen: every check is listed at once and fills in as it finishes, a spinner on each
// one still running. Read-only. r checks again, this time asking GitHub too.
type Check struct {
	specs   []engine.CheckSpec
	results []*engine.Check
	started []time.Time
	took    []time.Duration
	gen     int
	online  bool
	sel     int
}

func NewCheck() *Check { return &Check{} }

type checkDone struct {
	gen, i int
	r      engine.Check
	took   time.Duration
}

func (k *Check) Title() string { return "Check" }
func (k *Check) Typing() bool  { return false }
func (k *Check) Animating() bool {
	for _, r := range k.results {
		if r == nil {
			return true
		}
	}
	return false
}

func (k *Check) Init(c *Ctx) tea.Cmd { return k.run(c) }

func (k *Check) run(c *Ctx) tea.Cmd {
	k.gen++
	k.specs = engine.Doctor(c.Host, c.Release, c.Top, c.Cache, c.Mac.FreeBytes, k.online, c.Term)
	k.results = make([]*engine.Check, len(k.specs))
	k.took = make([]time.Duration, len(k.specs))
	gen := k.gen
	var cmds []tea.Cmd
	for i, sp := range k.specs {
		i, sp := i, sp
		cmds = append(cmds, func() tea.Msg {
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			r := sp.Run(ctx)
			return checkDone{gen, i, r, time.Since(start)}
		})
	}
	return tea.Batch(cmds...)
}

func (k *Check) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case checkDone:
		if msg.gen == k.gen && msg.i < len(k.results) {
			r := msg.r
			k.results[msg.i], k.took[msg.i] = &r, msg.took
		}
	case tea.KeyPressMsg:
		switch msg.String() {
		case "r":
			k.online = true
			return k.run(c)
		case "up", "k":
			k.sel = max(0, k.sel-1)
		case "down", "j":
			k.sel = min(len(k.specs)-1, k.sel+1)
		case "enter":
			if done, fails, _ := k.tally(); done && fails == 0 {
				return Go(ScreenInstaller)
			}
		}
	}
	return nil
}

func (k *Check) tally() (done bool, fails, warns int) {
	done = true
	for _, r := range k.results {
		switch {
		case r == nil:
			done = false
		case r.State == engine.Fail:
			fails++
		case r.State == engine.Warn:
			warns++
		}
	}
	return
}

func (k *Check) Hints(c *Ctx) []style.Hint {
	h := []style.Hint{{Keys: "r", Action: "check again, online", Weight: 1}, {Keys: "esc", Action: "sidebar", Weight: 4}}
	if done, fails, _ := k.tally(); done && fails == 0 {
		h = append([]style.Hint{{Keys: "enter", Action: "make the installer"}}, h...)
	}
	return h
}

func (k *Check) View(c *Ctx, w, h int) []string {
	s := c.S
	done, fails, warns := k.tally()
	out := []string{""}
	switch {
	case !done:
		out = append(out, c.Spinner()+s.Title.Render(" Checking this Mac"))
	case fails > 0:
		out = append(out, glyph(s, engine.Fail)+s.Title.Render(fmt.Sprintf(" Not ready: %d %s the installer", fails, plural(fails, "check stops", "checks stop"))))
	case warns > 0:
		out = append(out, glyph(s, engine.OK)+s.Title.Render(" Ready to make the installer")+s.Base.Render(fmt.Sprintf("   %d to note", warns)))
	default:
		out = append(out, glyph(s, engine.OK)+s.Title.Render(" Ready to make the installer"))
	}
	out = append(out, "")
	p := c.On()
	ps := p.S
	pw := min(w, 120)
	// A Lip Gloss table: the mark, the check, what it found (wrapped), and how long it took; a fix sits under its row.
	var data [][]string
	for i, sp := range k.specs {
		r := k.results[i]
		mark, detail, took := p.Spinner(), ps.Muted.Render(sp.Doing+"…"), ""
		if r != nil {
			mark, detail = glyph(ps, r.State), r.Detail
			if pw >= 90 && k.took[i] >= time.Millisecond {
				took = fmtDur(k.took[i])
			}
		}
		data = append(data, []string{mark, sp.Name, detail, took})
		if r != nil && r.Fix != "" {
			data = append(data, []string{"", "", ps.Info.Render("→ ") + r.Fix, ""})
		}
	}
	t := table.New().Border(lipgloss.HiddenBorder()).BorderTop(false).BorderBottom(false).BorderLeft(false).
		BorderRight(false).BorderHeader(false).BorderColumn(false).Width(pw - 4).Wrap(true).Rows(data...).
		StyleFunc(func(row, col int) lipgloss.Style {
			switch col {
			case 0:
				return lipgloss.NewStyle().Width(2)
			case 1:
				return ps.Title.Width(12)
			case 3:
				return ps.Muted.Width(8).Align(lipgloss.Right)
			}
			return ps.Base
		})
	rows := strings.Split(t.Render(), "\n")
	out = append(out, Panel(c, "Checks", "read-only: nothing is changed", rows, pw, 0)...)
	if done {
		out = append(out, "")
		if fails == 0 {
			out = append(out, s.Action.Render(" enter ")+s.Base.Render("  ")+s.Title.Render("Make the USB installer"))
		} else {
			out = append(out, s.Base.Render("Fix what stops it, then press r to check again."))
		}
	}
	return out
}

func fmtDur(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
