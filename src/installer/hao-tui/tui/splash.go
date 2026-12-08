package tui

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/harmonica"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// wordmark is "hao" in half blocks. It carries the app's only gradient text.
var wordmark = []string{
	"██                          ",
	"██▀▀▀▀▄▄  ▀▀▀▀▀▀▄▄  ▄▄▀▀▀▀▄▄",
	"██    ██  ▄▄▀▀▀▀██  ██    ██",
	"▀▀    ▀▀  ▀▀▀▀▀▀▀▀    ▀▀▀▀  ",
}

// splash is the one authored moment: the wordmark draws in on a spring, the four sources' strip arrives under it, one
// highlight passes over the letters, and the app opens. It takes 1.6 seconds, and any key skips it.
type splash struct {
	frame        int
	drawn, under *spring
}

const (
	splashFrames = 48
	lineFrom     = 11 // the frame the sources' line starts
	wordsFrom    = 15 // the line of words
	shineFrom    = 20 // the highlight, for as many frames
)

func newSplash() *splash {
	p := &splash{drawn: newSpring(0), under: newSpring(0)}
	p.drawn.s = harmonica.NewSpring(harmonica.FPS(fps), 5, 1) // slower than the app's own springs
	p.under.s = harmonica.NewSpring(harmonica.FPS(fps), 5.5, 1)
	p.drawn.aim(float64(ansi.StringWidth(wordmark[0])), true)
	return p
}

// step advances one frame and reports the end.
func (p *splash) step() bool {
	if p.frame++; p.frame >= lineFrom {
		p.under.aim(1, true)
	}
	p.drawn.step()
	p.under.step()
	return p.frame >= splashFrames
}

func (p *splash) view(l *look, w, h int, version string) []string {
	ww := ansi.StringWidth(wordmark[0])
	shine := -10.0
	if at := p.frame - shineFrom; at >= 0 && at < shineFrom {
		shine = float64(at) / shineFrom * float64(ww+8)
	}
	var rows []string
	for _, r := range wordmark {
		rows = append(rows, glow(l, r, int(p.drawn.pos+0.5), shine))
	}
	words := ""
	if p.frame >= wordsFrom {
		words = l.s.Muted.Render(version)
	}
	rows = append(rows, rule(l, ww, p.under.pos, "▀"), "", words)
	return strings.Split(lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, lipgloss.JoinVertical(lipgloss.Center, rows...)), "\n")
}

// glow is ROW in the theme's gradient. The cells from DRAWN on are blank, and those around SHINE are lifted towards white.
func glow(l *look, row string, drawn int, shine float64) string {
	cells := []rune(row)
	for i := drawn; i < len(cells); i++ {
		cells[i] = ' '
	}
	if l.s.NoColor {
		return string(cells)
	}
	var stops []color.Color
	for _, g := range l.theme.Glow {
		stops = append(stops, lipgloss.Color(g))
	}
	var b strings.Builder
	for i, c := range lipgloss.Blend1D(len(cells), stops...) {
		if d := max(float64(i)-shine, shine-float64(i)); d < 4 {
			c = lipgloss.Blend1D(21, c, lipgloss.Color(l.s.Tokens.Emphasis))[int(11*(1-d/4))]
		}
		b.WriteString(l.s.Base.Foreground(c).Bold(true).Render(string(cells[i])))
	}
	return b.String()
}

func smallName(l *look) string {
	if l.s.NoColor {
		return l.s.Title.Render("hao")
	}
	return glow(l, "hao", 3, -10)
}

// makeFacts are the facts band of Make installer: the first step's four (this Mac, the release, the Mac it is for, the
// time), the drive's, the plan's, and how the job ended.
func (m *UI) makeFacts(r *run) []tile {
	on, f := surface(&m.look).s, &m.make
	var get int64
	for _, n := range f.offer.Sources {
		get += n
	}
	release := tile{"Release", m.o.Version, "not signed", on.Mark(engine.Warn)}
	if m.o.Tools.Signed() {
		release.status, release.mark = "signed", on.Mark(engine.OK)
	}
	took := ""
	if r != nil {
		took = span(r.board.At.Sub(r.board.Began))
	}
	drive := tile{"Drive", f.c.Drive.ID, driveName(f.c.Drive), ""}
	ready := tile{"Installer", "ready", "on " + f.c.Drive.ID, on.Mark(engine.OK)}
	if f.c.Drive.ID == "" { // a job shown without the questions before it
		drive, ready.status = tile{"Drive", "the USB drive", "", ""}, ""
	}
	switch {
	case r != nil && r.err == nil:
		return []tile{ready, drive, {"Took", took, "from erase to written", ""}, release}
	case r != nil && r.stopped():
		return []tile{{"Installer", "stopped", "nothing more is done", on.Mark(engine.Warn)}, drive, {"Ran", took, "", ""}, release}
	case r != nil:
		return []tile{{"Installer", "failed", "what is done is kept", on.Mark(engine.Fail)}, drive, {"Ran", took, "", ""}, release}
	case f.stage == stageDrive:
		return []tile{m.forTile(on), {"Drive", "at least " + engine.HumanSize(f.offer.Minimum), "it is erased", on.Mark(engine.Warn)},
			{"Download", engine.HumanSize(get), "kept for next time", ""}, release}
	case f.stage == stagePlan && f.brief != nil:
		b := f.brief
		space := tile{"Space", "needs " + amount(b.Need, b.Free), "free on this Mac", on.Mark(engine.OK)}
		if b.Free > 0 && b.Free < b.Need {
			space.mark = on.Mark(engine.Fail)
		}
		time := tile{"Time", "not known", "", ""}
		if b.Minutes > 0 {
			time = tile{"Time", fmt.Sprintf("about %d min", b.Minutes), "after the download", ""}
		}
		return []tile{{"Download", engine.HumanSize(b.Download), fmt.Sprintf("%d files", b.Files), ""}, space, time, release}
	case f.stage == stagePlan:
		return nil
	}
	return m.firstTiles()
}

// forTile is the Mac the installer is for, and what its drivers cover.
func (m *UI) forTile(on style.Styles) tile {
	f := &m.make
	c := f.c.Mac
	if f.stage == stageMac && len(f.macs) > 0 {
		c = f.macs[f.mac]
	}
	t := tile{"For", c.Model, macNote(c), on.Mark(engine.OK)}
	if c.Kind == "other" {
		t.mark = on.Mark(engine.Warn)
		if c.Model == "" {
			t.value = "another Mac"
		}
	}
	if parts := m.o.Installer.Drivers(c.Model); len(parts) > 0 {
		if bad, _ := problems(parts); len(bad) > 0 {
			t.status, t.mark = "none for "+strings.ToLower(bad[0].Name), on.Mark(engine.Warn)
		}
	}
	return t
}

// makeNext is the next band of Make installer: the step's one action, and what follows it. It is empty while the job runs.
func (m *UI) makeNext(r *run) next {
	f := &m.make
	switch {
	case r.running():
		return next{}
	case r != nil && r.err == nil:
		return next{does: "make another", then: "the Mac stays chosen; a drive is asked for"}
	case r != nil:
		return next{does: "try again", then: "what is done is kept"}
	case f.stage == stageMac && len(f.macs) > 0:
		return next{does: "choose this Mac", then: "then the USB drive"}
	case f.stage == stageDrive && f.driveQ != nil && !f.scanning:
		return next{does: "use this drive", then: "then hao checks this Mac and the drive"}
	case f.stage == stagePlan && f.ready():
		return next{does: "Erase " + f.c.Drive.ID + " and make the installer", then: "nothing is erased before you type its name", erases: true}
	case f.stage == stagePlan && !f.checking && f.brief != nil:
		return next{blocked: "Not ready. Solve the problem above, then press r."}
	}
	return next{}
}

// firstTiles are the first step's four facts: this Mac, the release, the Mac it is for, the time.
func (m *UI) firstTiles() []tile {
	on, f := surface(&m.look).s, &m.make
	var out []tile
	if t := m.o.This; t.FreeBytes > 0 {
		chip := "Apple silicon"
		if t.Intel {
			chip = "Intel"
		}
		room := tile{"This Mac", engine.HumanSize(t.FreeBytes) + " free", chip, ""}
		if need := f.offer.Need; need > 0 {
			room.status, room.mark = "needs "+engine.HumanSize(need), on.Mark(engine.OK)
			if t.FreeBytes < need {
				room.mark = on.Mark(engine.Fail)
			}
		}
		out = append(out, room)
	}
	release := tile{"Release", m.o.Version, "not signed", on.Mark(engine.Warn)}
	if m.o.Tools.Signed() {
		release.status, release.mark = "signed", on.Mark(engine.OK)
	}
	out = append(out, release)
	if len(f.macs) > 0 {
		out = append(out, m.forTile(on))
	}
	var get int64
	for _, n := range f.offer.Sources {
		get += n
	}
	if n := f.offer.Minutes; n > 0 {
		out = append(out, tile{"Time", fmt.Sprintf("about %d min", n), engine.HumanSize(get) + " to download", ""})
	}
	return out
}
