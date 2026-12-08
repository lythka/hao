package dialog

import (
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Reader shows a text that may be longer than the window: the release's details, the licences.
type Reader struct {
	Name, Title string
	// Text gives the lines for a width.
	Text func(s style.Styles, w int) []string

	v viewport.Model
	w int
}

// ID implements Dialog.
func (d *Reader) ID() string { return d.Name }

// Update implements Dialog.
func (d *Reader) Update(msg tea.Msg) (Action, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc", "enter", "q":
			return Close{}, nil
		case "home":
			d.v.GotoTop()
		case "end":
			d.v.GotoBottom()
		}
	}
	var cmd tea.Cmd
	d.v, cmd = d.v.Update(msg)
	return nil, cmd
}

// Draw implements Dialog.
func (d *Reader) Draw(s style.Styles, w, h int) Content {
	w = min(w, 84)
	if d.w != w { // the text is wrapped again only when the width changes: the licences are long
		at := d.v.YOffset()
		if d.w == 0 {
			d.v = viewport.New()
		}
		d.w = w
		d.v.SetWidth(w)
		d.v.SetContentLines(d.Text(s, w))
		d.v.SetYOffset(at)
	}
	d.v.SetHeight(min(h, d.v.TotalLineCount()))
	c := Content{Title: d.Title, Width: w, Lines: strings.Split(d.v.View(), "\n"), Keys: []key.Binding{Key("esc", "close")}}
	if d.v.TotalLineCount() > d.v.Height() {
		c.Keys = []key.Binding{Key("↑↓", "scroll"), Key("space", "next page"), Key("esc", "close")}
	}
	return c
}

// HelpID is the key list's ID.
const HelpID = "help"

// Help lists every key that does something now.
type Help struct{ Groups [][]key.Binding }

// ID implements Dialog.
func (d *Help) ID() string { return HelpID }

// Update implements Dialog.
func (d *Help) Update(msg tea.Msg) (Action, tea.Cmd) {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc", "enter", "?", "q":
			return Close{}, nil
		}
	}
	return nil, nil
}

// Draw implements Dialog.
func (d *Help) Draw(s style.Styles, w, _ int) Content {
	h := help.New()
	h.FullSeparator = "    "
	h.SetWidth(w)
	h.Styles = help.Styles{FullKey: s.Key, FullDesc: s.Base, FullSeparator: s.Base, Ellipsis: s.Muted}
	return Content{Title: "Keys", Lines: strings.Split(h.FullHelpView(d.Groups), "\n"), Keys: []key.Binding{Key("esc", "close")}}
}
