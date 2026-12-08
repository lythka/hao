package app

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// Settings is a huh form for what the app keeps between runs: the theme (moving previews it), motion, and the
// glyphs. It lives on the main canvas, not in an overlay, so huh's own spacing sits on the theme's ground.
type Settings struct {
	form            *huh.Form
	themeID, motion string
	glyphs          string
	shown           string // the theme being previewed, to send a preview only on change
	width           int
}

func NewSettings() *Settings { return &Settings{} }

func (st *Settings) Title() string   { return "Settings" }
func (st *Settings) Typing() bool    { return true } // huh owns every key while it is open
func (st *Settings) Animating() bool { return false }
func (st *Settings) OwnsQuit()       {}
func (st *Settings) AtStart() bool   { return true }

// Restyle rebuilds the form in the new theme, keeping the answers so far: huh fields keep the theme they were
// made with. A preview only happens on the first field, which a rebuilt form focuses.
func (st *Settings) Restyle(c *Ctx) {
	if st.form != nil {
		st.make(c)
	}
}

func (st *Settings) Init(c *Ctx) tea.Cmd { return st.build(c) }

func (st *Settings) build(c *Ctx) tea.Cmd {
	st.themeID, st.shown = c.Theme.ID, c.Theme.ID
	st.motion = "on"
	if !c.Motion {
		st.motion = "off"
	}
	st.glyphs = "unicode"
	if c.Glyphs < style.TierUnicode {
		st.glyphs = "box"
	}
	return st.make(c)
}

// make builds the form from the current answers.
func (st *Settings) make(c *Ctx) tea.Cmd {
	var opts []huh.Option[string]
	for _, th := range theme.All() {
		label := th.Name
		if th.Kind != theme.Original {
			label += "  (" + string(th.Kind) + ")"
		}
		opts = append(opts, huh.NewOption(label, th.ID))
	}
	st.form = huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().Title("Theme").Description("All dark. Moving previews it on the whole app.").
			Options(opts...).Height(9).Value(&st.themeID),
		huh.NewSelect[string]().Title("Motion").Description("Off keeps counts, bars and times; it drops springs and the splash.").
			Options(huh.NewOption("On", "on"), huh.NewOption("Off", "off")).Value(&st.motion),
		huh.NewSelect[string]().Title("Glyphs").Description("Box drawing for terminals without full Unicode.").
			Options(huh.NewOption("Unicode", "unicode"), huh.NewOption("Box drawing and ASCII", "box")).Value(&st.glyphs),
	)).WithTheme(c.S.Huh()).WithAccessible(c.Accessible).WithShowHelp(false)
	return st.form.Init()
}

// SettingsDone carries the saved choices to the app.
type settingsDone struct {
	theme  string
	motion bool
	tier   style.Tier
}

func (st *Settings) Update(c *Ctx, msg tea.Msg) tea.Cmd {
	if st.form == nil {
		return nil
	}
	if k, ok := msg.(tea.KeyPressMsg); ok && k.String() == "esc" {
		id := c.Theme.ID
		if st.shown != id { // put the previewed theme back
			id = st.shown
		}
		cmd := st.build(c)
		return tea.Batch(cmd, func() tea.Msg { return ThemeMsg{ID: id} }, Go(ScreenHome))
	}
	if _, ok := msg.(animMsg); ok {
		return nil
	}
	m, cmd := st.form.Update(msg)
	if f, ok := m.(*huh.Form); ok {
		st.form = f
	}
	var cmds []tea.Cmd
	cmds = append(cmds, cmd)
	if st.themeID != c.Theme.ID && st.form.State == huh.StateNormal {
		id := st.themeID
		cmds = append(cmds, func() tea.Msg { return ThemeMsg{ID: id} })
	}
	if st.form.State == huh.StateCompleted {
		tier := style.TierUnicode
		if st.glyphs == "box" {
			tier = style.TierBox
		}
		done := settingsDone{theme: st.themeID, motion: st.motion == "on", tier: tier}
		st.shown = st.themeID
		cmds = append(cmds, func() tea.Msg { return done }, st.build(c))
	}
	return tea.Batch(cmds...)
}

func (st *Settings) Hints(c *Ctx) []style.Hint {
	return []style.Hint{{Keys: "↑↓", Action: "choose"}, {Keys: "enter", Action: "next, then save", Weight: 1}, {Keys: "esc", Action: "leave unsaved", Weight: 2}}
}

func (st *Settings) View(c *Ctx, w, h int) []string {
	s := c.S
	out := []string{"", s.Title.Render("Settings"), s.Muted.Render("Kept in ~/Library/Application Support/hao/tui.json for next time."), ""}
	if st.form == nil {
		return out
	}
	st.form.WithWidth(min(w, 72))
	return append(out, strings.Split(st.form.View(), "\n")...)
}
