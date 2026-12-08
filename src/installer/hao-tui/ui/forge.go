package ui

import (
	"fmt"
	"image/color"
	"math"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// SetMotion turns the run bar's spring on or off (Settings → Motion, HAO_REDUCED_MOTION).
func (m *Model) SetMotion(on bool) { m.motion = on }

// Animating: the run bar animates on its own frames (Bubbles progress), not on the app's clock.
func (m *Model) Animating() bool { return false }

// Frame does nothing: nothing in the installer moves on the app's clock.
func (m *Model) Frame() {}

// aim moves the run bar to the run's progress: a spring when motion is on (Bubbles progress), at once otherwise.
func (m *Model) aim() tea.Cmd {
	if !m.motion {
		return nil
	}
	return m.runBar.SetPercent(m.fraction())
}

// barView is the run bar, w wide, with its percentage.
func (m *Model) barView(w int) string {
	m.runBar.SetWidth(w)
	if !m.motion {
		return m.runBar.ViewAs(m.fraction())
	}
	return m.runBar.View()
}

// left is time left as a range from this run's measured pace: what is done so far, how long it took, the rest at
// that pace, widened while there is little to go on. Before a twentieth of the run there is no estimate.
func (m *Model) left() string {
	f := m.fraction()
	el := m.o.Now().Sub(m.started)
	if f < 0.05 || el <= 0 {
		return "measuring the pace…"
	}
	rest := el.Seconds() * (1 - f) / f
	spread := 0.15 + 0.35*(1-f) // wide at first, narrowing as the run goes
	lo, hi := rest*(1-spread), rest*(1+spread)
	if hi < 90 {
		return fmt.Sprintf("about %.0f–%.0f s left", math.Max(1, lo), math.Ceil(hi))
	}
	return fmt.Sprintf("about %.0f–%.0f min left", math.Max(1, math.Floor(lo/60)), math.Ceil(hi/60))
}

// notify is the terminal's desktop notification (OSC 9: iTerm2, Ghostty, kitty, WezTerm; Terminal.app ignores it).
func notify(text string) tea.Cmd { return tea.Raw(ansi.Notify("hao: " + text)) }

var _ = time.Second

// SetOrigins sets the four sources' colours (Golden Gate, Tahoe, OCLP, hao) from the app's theme.
func (m *Model) SetOrigins(o [4]string) {
	for i, c := range o {
		m.origins[i] = lipgloss.Color(c)
	}
}

func (m *Model) origin(i int) color.Color {
	if m.origins[i] == nil {
		if th, ok := theme.Get("hao"); ok {
			m.SetOrigins(th.Origins)
		}
	}
	return m.origins[i]
}
