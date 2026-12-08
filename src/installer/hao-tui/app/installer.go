package app

import (
	"charm.land/bubbles/v2/help"
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/ui"
)

// Installer is create-installer inside the app: the ui package's questions, erase dialog and build, drawn in the
// main region. The app keeps the header, sidebar and footer.
type Installer struct {
	m   *ui.Model
	opt ui.Options
}

// NewInstaller wraps the installer; o.Embedded is set here, and with a context the plan shows the composed image.
func NewInstaller(o ui.Options, c *Ctx) *Installer {
	o.Embedded = true
	if c != nil && c.Comp != nil {
		o.ImageRow = func() string {
			if c.Bundle != "" { // a built image from Images goes on the drive instead of the installation files
				return "the built image " + filepath.Base(c.Bundle) + " · " + tildePath(c.Bundle) + " (i in Images changes it)"
			}
			k := c.Comp
			recipes, _, _, unproven := k.Stats()
			v := fmt.Sprintf("%d packs, %d recipes from this release, as Configure shows", len(k.Chosen()), recipes)
			if unproven > 0 {
				v += fmt.Sprintf("; %d not proven on this Mac", unproven)
			}
			if k.Saved != "" {
				v += " · " + tildePath(k.Saved)
			}
			return v
		}
		o.Aside = func(w, h int) []string {
			return Panel(c, "Your image", "i changes it", imageSummary(c, w-4, 1), w, h)
		}
		o.OnChoose = func(model string) {
			if c.Comp.Model.ID != model {
				c.Comp.SetModel(model)
			}
		}
	}
	m := ui.New(o)
	if c != nil {
		m.SetMotion(c.Motion)
		m.SetOrigins(c.Theme.Origins)
	}
	return &Installer{m: m, opt: o}
}

// Model is the wrapped installer, for the end card when the app exits.
func (i *Installer) Model() *ui.Model { return i.m }

func (i *Installer) Title() string       { return "Make installer" }
func (i *Installer) Typing() bool        { return i.m.Typing() }
func (i *Installer) Animating() bool     { return i.m.Animating() }
func (i *Installer) AtStart() bool       { return i.m.AtFirst() }
func (i *Installer) Init(c *Ctx) tea.Cmd { return i.m.Init() }

// OwnsQuit: q belongs to the installer (during a build the first q only arms the stop).
func (i *Installer) OwnsQuit() {}
func (i *Installer) Restyle(c *Ctx) {
	i.m.SetStyles(c.S)
	i.m.SetMotion(c.Motion)
	i.m.SetOrigins(c.Theme.Origins)
}
func (i *Installer) Stop(c *Ctx) tea.Cmd { return i.m.Stop() }
func (i *Installer) Progress() (int, bool) {
	return i.m.Running()
}
func (i *Installer) Status() *tea.ProgramStatus { return i.m.Status() }

func (i *Installer) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case animMsg:
		i.m.SetMotion(c.Motion)
		return nil
	case tea.WindowSizeMsg:
		return nil
	case ui.LeaveMsg:
		if msg.Done {
			return tea.Batch(Go(ScreenHome), Toast("ok", "the USB installer is ready"))
		}
		return Go(ScreenHome)
	}
	_, cmd := i.m.Update(msg)
	return cmd
}

// Keys is the installer's key map for the ? list: its full help, the keys that do something where the user is.
func (i *Installer) Keys() help.KeyMap { return i.m.Keys() }

// Hints: none; the footer renders the key map (Keys).
func (i *Installer) Hints(c *Ctx) []style.Hint { return nil }

func (i *Installer) View(c *Ctx, w, h int) []string {
	i.m.SetSize(w, h)
	return strings.Split(i.m.Body(w, h), "\n")
}
