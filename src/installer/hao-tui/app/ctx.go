// Package app is the hao app: one full-screen program with a sidebar of screens (Home, Make installer, Check,
// Release, How it works, Themes), a command palette, a theme switcher, help and toasts. It owns the terminal and
// the theme; each screen draws its own region and decides nothing about disks (package engine does).
package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"charm.land/bubbles/v2/spinner"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/harmonica"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// Ctx is what every screen reads: the theme and its styles, the release and this Mac, and the clock.
type Ctx struct {
	Theme   theme.Theme
	S       style.Styles
	Release *engine.Release
	Data    engine.Data
	Mac     engine.ThisMac
	Host    engine.Host
	Top     string // the hao tree: tools/hao/data, pipeline/build-weights.json
	Cache   string // download cache
	Now     func() time.Time
	Motion  bool // springs and the splash; off keeps counts, bars and times
	Demo    bool // a pretend Mac and run: says so in the header
	Term    engine.TermInfo
	NoColor bool
	Glyphs  style.Tier
	Comp    *Composition // what the image contains: the Image screen's choice, read by Home and the installer
	// Accessible: forms ask one plain question at a time (huh's accessible mode), for screen readers.
	Accessible  bool
	Hao         engine.Hao // the Python hao, for what the app runs rather than ports (Tools, NetBoot)
	HaveHao     bool
	ReleasePath string   // the release.json the app read
	Shelf       *Shelf   // the images this Mac has built (Images, Make installer, NetBoot)
	Bundle      string   // the built image the USB installer carries instead of the installation files, or ""
	NetImages   []string // the built images NetBoot offers

	frame int // the animation clock's frame, for spinners
}

// Styles builds the style set for a theme.
func Styles(th theme.Theme, noColor bool, tier style.Tier) style.Styles {
	opts := []style.Option{style.WithGlyphs(tier)}
	if noColor {
		opts = append(opts, style.WithoutColor())
	}
	return style.New(th.Tokens, opts...)
}

// SetTheme switches the theme everywhere at once.
func (c *Ctx) SetTheme(th theme.Theme) {
	c.Theme = th
	c.S = Styles(th, c.NoColor, c.Glyphs)
}

// Spinner is the frame of the one spinner style the app uses, from the animation clock.
func (c *Ctx) Spinner() string {
	if !c.Motion {
		return c.S.Muted.Render("…")
	}
	frames := spinner.Dot.Frames // the Bubbles spinner's frames, stepped by the app's one animation clock
	if c.S.Glyphs.Tier < style.TierUnicode {
		frames = spinner.Line.Frames
	}
	return c.S.Focus.Render(frames[(c.frame/2)%len(frames)])
}

// The animation clock: one tick drives every spring and spinner, and it runs only while something moves.
const fps = 30

type animMsg struct{}

func animTick() tea.Cmd {
	return tea.Tick(time.Second/fps, func(time.Time) tea.Msg { return animMsg{} })
}

// Spring is a value that settles on its target, critically damped (no bounce), in about 200 ms.
type Spring struct {
	s            harmonica.Spring
	Pos, vel, To float64
}

// NewSpring starts at v.
func NewSpring(v float64) Spring {
	return Spring{s: harmonica.NewSpring(harmonica.FPS(fps), 9.0, 1.0), Pos: v, To: v}
}

// Aim sets the target; without motion the value is there at once.
func (p *Spring) Aim(to float64, motion bool) {
	p.To = to
	if !motion {
		p.Pos, p.vel = to, 0
	}
}

// Step advances one frame; it reports whether it is still moving. Without motion it jumps.
func (p *Spring) Step(motion bool) bool {
	if !motion {
		p.Pos, p.vel = p.To, 0
		return false
	}
	p.Pos, p.vel = p.s.Update(p.Pos, p.vel, p.To)
	if d := p.Pos - p.To; d*d < 1e-6 && p.vel*p.vel < 1e-6 {
		p.Pos, p.vel = p.To, 0
		return false
	}
	return true
}

// Prefs are what the app keeps between runs.
type Prefs struct {
	Theme  string `json:"theme"`
	Motion *bool  `json:"motion,omitempty"`
	Glyphs string `json:"glyphs,omitempty"` // "unicode" or "box"
}

// PrefsPath is ~/Library/Application Support/hao/tui.json.
func PrefsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "hao", "tui.json")
}

// LoadPrefs reads the saved preferences, or none.
func LoadPrefs(path string) Prefs {
	var p Prefs
	if path == "" {
		return p
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	return p
}

// SavePrefs writes them; a failure only costs the choice next time.
func SavePrefs(path string, p Prefs) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
