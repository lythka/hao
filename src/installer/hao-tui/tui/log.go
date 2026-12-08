package tui

import (
	"fmt"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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
}

func (g *logView) add(at time.Time, level work.Level, text string) {
	g.lines = append(g.lines, logLine{at, level, text})
	if g.back > 0 {
		g.back++ // what is being read stays where it is
	}
	if n := len(g.lines) - maxLog; n > 0 {
		g.lines, g.dropped = g.lines[n:], g.dropped+n
	}
}

// key scrolls. PAGE is how many lines are shown.
func (g *logView) key(k tea.KeyPressMsg, page int) {
	switch k.String() {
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

func (g *logView) view(l *look, title string, w, h int) []string {
	s := l.s
	head := s.Title.Render(title) + s.Muted.Render("  log")
	switch {
	case g.back > 0:
		head += s.Muted.Render(fmt.Sprintf(", %d newer lines below", g.back))
	case g.dropped > 0:
		head += s.Muted.Render(fmt.Sprintf(", the newest %d lines", maxLog))
	}
	if len(g.lines) == 0 {
		return []string{head, "", s.Muted.Render("Nothing is logged yet")}
	}
	v := viewport.New(viewport.WithWidth(w), viewport.WithHeight(h-2))
	from := max(0, len(g.lines)-g.back-(h-2))
	var rows []string
	for _, x := range g.lines[from : len(g.lines)-g.back] {
		st := map[work.Level]lipgloss.Style{work.Info: s.Base, work.Warn: s.Warning, work.Error: s.Error}[x.level]
		for i, t := range wrap(x.text, w-10) {
			stamp := "        "
			if i == 0 {
				stamp = x.at.Format("15:04:05")
			}
			rows = append(rows, s.Muted.Render(stamp+"  ")+st.Render(t))
		}
	}
	v.SetContentLines(rows)
	v.GotoBottom()
	return append([]string{head, ""}, v.View())
}
