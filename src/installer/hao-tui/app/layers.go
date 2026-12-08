package app

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// Layers explains how an image is built: the build's layers, bottom first, as a stack in origin colours, and what
// each one does. The order and the words are pipeline/stages/golden-image.py's LAYERS, the build's own table.
type Layers struct {
	sel   int
	stack Spring // how many layers are drawn; on first open they stack up from the bottom
}

type layer struct {
	name, does string
	origin     int
}

var imageLayers = []layer{
	{"layout", "the target disk: GPT, one APFS container, its System volume", engine.OriginTools},
	{"golden-system", "the macOS 27 System itself, copied from Golden Gate's own filesystem image", engine.OriginGoldenGate},
	{"group-volumes", "Data grouped with System, then the Preboot, Recovery and VM volumes", engine.OriginGoldenGate},
	{"golden-finalize", "the Data template and firmlinks; Tahoe's Intel kexts, because macOS 27 has no Intel drivers; the Darwin 27 x86_64 kernel; Tahoe's native x86_64 code that 27 lacks", engine.OriginTahoe},
	{"boot-and-esp", "Tahoe's Intel Preboot and Recovery files, because 27 has none; the generated OpenCore boot partition", engine.OriginTahoe},
	{"hardware", "OCLP's legacy hardware overlay: HD 4000 Metal and OpenGL, wireless, audio", engine.OriginOCLP},
	{"recipes", "hao's recipes in set order: the Darwin 27 kernel collection, the userspace fixes, the runtime that runs ARM-only programs", engine.OriginHao},
	{"cache-build", "the shared cache, built and verified from the prepared inputs", engine.OriginHao},
	{"cache-install", "the verified cache installed, and the recipes that follow it", engine.OriginHao},
	{"snapshot", "the Preboot update, bless and the System snapshot", engine.OriginGoldenGate},
	{"posts", "the recipes that run on the sealed System: the OpenCore configuration", engine.OriginHao},
	{"efi-bundle", "the final boot partition, exported with a manifest for the install", engine.OriginOCLP},
}

// layerIndex is the layer named NAME (golden-image.py LAYERS), or -1.
func layerIndex(name string) int {
	for i, l := range imageLayers {
		if l.name == name {
			return i
		}
	}
	return -1
}

// A brick is one layer as a build sees it.
type brick int

const (
	brickBuilt   brick = iota // in the image: its source's colour
	brickRunning              // being laid now: its colour, the focus mark beside it, pulsing
	brickWaiting              // not yet: a muted outline
	brickFailed               // the build stopped here
)

// stack draws the layers bottom first as bricks STACKW wide, top row first. DRAWN is how many have risen (the
// entrance); SEL gets the focus mark; STATE says how each one looks; TALL gives each a lower edge.
func stack(c *Ctx, stackW, drawn, sel int, tall bool, state func(i int) brick) []string {
	s := c.S
	var out []string
	for i := len(imageLayers) - 1; i >= 0; i-- {
		ly := imageLayers[i]
		if i >= drawn {
			out = append(out, "")
			if tall {
				out = append(out, "")
			}
			continue
		}
		fill := c.Theme.Tokens.BorderStrong
		if ly.origin < 4 {
			fill = c.Theme.Origins[ly.origin]
		}
		st := lipgloss.NewStyle().Background(lipgloss.Color(fill)).Foreground(lipgloss.Color(theme.OnFill(fill)))
		b := state(i)
		switch b {
		case brickWaiting:
			st = lipgloss.NewStyle().Background(lipgloss.Color(c.Theme.Tokens.Surface)).Foreground(lipgloss.Color(c.Theme.Tokens.Muted))
		case brickFailed:
			st = s.Error.Reverse(true)
		case brickRunning:
			if c.Motion && (c.frame/12)%2 == 1 { // a slow pulse: the layer being laid
				st = st.Faint(true)
			}
		}
		if i == sel || b == brickRunning {
			st = st.Bold(true)
		}
		if c.NoColor {
			st = lipgloss.NewStyle().Reverse(i == sel || b == brickRunning).Faint(b == brickWaiting)
		}
		mark := s.Base.Render("  ")
		switch {
		case b == brickRunning:
			mark = c.Spinner() + s.Base.Render(" ")
		case i == sel:
			mark = s.Focus.Render(s.Glyphs.Focus) + s.Base.Render(" ")
		}
		origin := engine.OriginNames[ly.origin]
		text := " " + ly.name + strings.Repeat(" ", max(1, stackW-len(ly.name)-len(origin)-2)) + origin + " "
		out = append(out, mark+st.Render(text))
		if tall { // a half row in the layer's colour: its lower edge, so two layers of one origin stay two bricks
			edge := lipgloss.NewStyle().Foreground(lipgloss.Color(fill)).Background(lipgloss.Color(c.S.Tokens.BG))
			if b == brickWaiting {
				edge = lipgloss.NewStyle().Foreground(lipgloss.Color(c.Theme.Tokens.Surface)).Background(lipgloss.Color(c.S.Tokens.BG))
			}
			if c.NoColor {
				edge = lipgloss.NewStyle()
			}
			out = append(out, s.Base.Render("  ")+edge.Render(strings.Repeat("▀", stackW)))
		}
	}
	return out
}

// legend is the four sources' swatches.
func legend(c *Ctx) string {
	s := c.S
	out := ""
	for i, n := range engine.OriginNames[:4] {
		sw := lipgloss.NewStyle().Foreground(lipgloss.Color(c.Theme.Origins[i])).Background(lipgloss.Color(c.S.Tokens.BG)).Render("■")
		if c.NoColor {
			sw = "■"
		}
		out += sw + s.Muted.Render(" "+n+"   ")
	}
	return out
}

func NewLayers() *Layers { return &Layers{sel: len(imageLayers) - 1, stack: NewSpring(0)} }

func (l *Layers) Title() string   { return "How it works" }
func (l *Layers) Typing() bool    { return false }
func (l *Layers) Animating() bool { return l.stack.Pos != l.stack.To }
func (l *Layers) Init(c *Ctx) tea.Cmd {
	l.stack.Aim(float64(len(imageLayers)), c.Motion)
	return nil
}

func (l *Layers) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case animMsg:
		l.stack.Step(c.Motion)
	case tea.KeyPressMsg:
		switch msg.String() {
		case "up", "k":
			l.sel = min(len(imageLayers)-1, l.sel+1) // up the stack
		case "down", "j":
			l.sel = max(0, l.sel-1)
		}
	}
	return nil
}

func (l *Layers) Hints(c *Ctx) []style.Hint {
	return []style.Hint{{Keys: "↑↓", Action: "layer"}, {Keys: "esc", Action: "sidebar", Weight: 4}}
}

func (l *Layers) View(c *Ctx, w, h int) []string {
	s := c.S
	out := []string{"", s.Title.Render("How an image is built")}
	out = append(out, s.Base.Render("Bottom first. Each layer's colour is where it comes from."))
	out = append(out, "")
	stackW := min(34, w/2)
	tall := h-len(out) >= len(imageLayers)*2+2
	drawn := int(l.stack.Pos + 0.5)
	stack := stack(c, stackW, drawn, l.sel, tall, func(int) brick { return brickBuilt })
	// The selected layer's words beside the stack when there is room, under it otherwise.
	cur := imageLayers[l.sel]
	detail := []string{s.Title.Render(cur.name), s.Muted.Render(fmt.Sprintf("layer %d of %d · from %s", l.sel+1, len(imageLayers), engine.OriginNames[cur.origin])), ""}
	dw := w - stackW - 8
	if dw >= 30 {
		detail = append(detail, wrap(cur.does, min(dw, 60), s.Base)...)
		for i := 0; i < max(len(stack), len(detail)); i++ {
			left, right := "", ""
			if i < len(stack) {
				left = stack[i]
			}
			if i < len(detail) {
				right = detail[i]
			}
			out = append(out, fit(left, stackW+4, s.Base)+s.Base.Render("  ")+right)
		}
	} else {
		out = append(out, stack...)
		out = append(out, "")
		detail = append(detail, wrap(cur.does, w, s.Base)...)
		out = append(out, detail...)
	}
	out = append(out, "")
	return append(out, legend(c))
}
