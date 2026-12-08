package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/harmonica"
)

// fps is the pace of the springs and the splash. Their clock runs only while one of them moves.
const fps = 30

type frameMsg struct{}

func frame() tea.Cmd {
	return tea.Tick(time.Second/fps, func(time.Time) tea.Msg { return frameMsg{} })
}

// spring is a value that settles on its target without overshooting, in about a fifth of a second.
type spring struct {
	s            harmonica.Spring
	pos, vel, to float64
}

func newSpring(at float64) *spring {
	return &spring{s: harmonica.NewSpring(harmonica.FPS(fps), 14, 1), pos: at, to: at}
}

// aim sets the target; without motion the value is there at once.
func (p *spring) aim(to float64, motion bool) {
	p.to = to
	if !motion {
		p.pos, p.vel = to, 0
	}
}

func (p *spring) moving() bool { return p.pos != p.to }

// step advances one frame.
func (p *spring) step() {
	p.pos, p.vel = p.s.Update(p.pos, p.vel, p.to)
	if d := p.pos - p.to; d*d < 1e-6 && p.vel*p.vel < 1e-4 {
		p.pos, p.vel = p.to, 0
	}
}
