package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/log/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// maxLog is how many lines are kept on the screen; the job's own log file has them all.
const maxLog = 2000

// logView is the job's log, behind the l key. It follows its end until the person scrolls up.
type logView struct {
	lines   []logLine
	dropped int
	back    int // lines between the end and what is shown; 0 follows
}

type logLine struct {
	at    time.Time
	level work.Level
	text  string
	done  bool // it says that a step ended well
}

func (g *logView) add(at time.Time, level work.Level, text string) {
	g.lines = append(g.lines, logLine{at: at, level: level, text: text})
	if g.back > 0 {
		g.back++ // what is being read stays where it is
	}
	if n := len(g.lines) - maxLog; n > 0 {
		g.lines, g.dropped = g.lines[n:], g.dropped+n
	}
}

// key scrolls. PAGE is how many lines are shown.
func (g *logView) key(k string, page int) {
	switch k {
	case "up", "k":
		g.back++
	case "down", "j":
		g.back--
	case "pgup", "b":
		g.back += max(1, page)
	case "pgdown", "space":
		g.back -= max(1, page)
	case "home":
		g.back = len(g.lines)
	case "end", "f":
		g.back = 0
	}
	g.back = max(0, min(g.back, len(g.lines)-page))
}

// wheel scrolls by the mouse.
func (g *logView) wheel(b tea.MouseButton, page int) {
	for range 3 {
		if b == tea.MouseWheelUp {
			g.key("up", page)
		} else {
			g.key("down", page)
		}
	}
}

// ended is the logger's level of a step that ended well: its mark is a check.
const ended = log.InfoLevel + 1

// format is LINES as Charm's logger writes them, in the app's roles. A line that only tells needs no word for its level.
func format(l *look, lines []logLine) []string {
	if len(lines) == 0 {
		return nil
	}
	var b strings.Builder
	var at time.Time
	lg := log.NewWithOptions(&b, log.Options{ReportTimestamp: true, TimeFormat: "15:04:05", TimeFunction: func(time.Time) time.Time { return at }})
	lg.SetColorProfile(colorprofile.TrueColor)
	if l.s.NoColor {
		lg.SetColorProfile(colorprofile.NoTTY)
	}
	st := log.DefaultStyles()
	st.Timestamp, st.Message = l.s.Muted, l.s.Base
	st.Levels = map[log.Level]lipgloss.Style{log.InfoLevel: lipgloss.NewStyle().SetString(" "), ended: l.s.Success.SetString(l.s.Glyphs.Check), log.WarnLevel: l.s.Warning.SetString(l.s.Glyphs.Warn), log.ErrorLevel: l.s.Error.SetString(l.s.Glyphs.Cross)}
	lg.SetStyles(st)
	for _, x := range lines {
		at = x.at
		level := map[work.Level]log.Level{work.Info: log.InfoLevel, work.Warn: log.WarnLevel, work.Error: log.ErrorLevel}[x.level]
		if x.done {
			level = ended
		}
		lg.Log(level, x.text)
	}
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}

// view is the whole log in W by H cells, long lines wrapped.
func (g *logView) view(l *look, title string, w, h int) []string {
	on := *l
	on.s = l.s.OnSurface()
	meta := "following"
	switch {
	case g.back > 0:
		meta = fmt.Sprintf("%d newer lines below", g.back)
	case g.dropped > 0:
		meta = fmt.Sprintf("the newest %d lines", maxLog)
	}
	if len(g.lines) == 0 {
		return l.s.Panel(title, "", []string{"", on.s.Muted.Render("Nothing is logged yet")}, w, h)
	}
	page := h - 4
	var out []string
	for _, t := range format(&on, g.lines[max(0, len(g.lines)-g.back-page):len(g.lines)-g.back]) {
		out = append(out, wrap(t, w-4)...)
	}
	return l.s.Panel(title, meta, append([]string{""}, out[max(0, len(out)-page):]...), w, h)
}
