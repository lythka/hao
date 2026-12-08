package dialog

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Confirm is a question with two answers as buttons: yes or no, or two things to do (Actions). The cursor starts on No,
// or on Yes when On is set. A yes or no question also takes y and n; one of two things to do takes only the arrows and
// enter, and esc closes it without either.
type Confirm struct {
	Name    string
	Title   string
	Text    []string
	Yes, No string // "Stop the job", "Stop and quit"
	Danger  bool
	Actions bool // the answers are two things to do, not yes and no
	On      bool // the answer under the cursor: true is Yes

	busy string
}

// ID implements Dialog.
func (d *Confirm) ID() string { return d.Name }

// Busy says what is happening now that the answer was yes.
func (d *Confirm) Busy(text string) { d.busy = text }

// Waits reports a question that is not answered yet.
func (d *Confirm) Waits() bool { return d.busy == "" }

// Update implements Dialog.
func (d *Confirm) Update(msg tea.Msg) (Action, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok || d.busy != "" {
		return nil, nil
	}
	switch k.String() {
	case "left", "right", "h", "l", "tab", "shift+tab":
		d.On = !d.On
	case "enter":
		return Answer{d.On}, nil
	case "y", "n":
		if !d.Actions {
			return Answer{k.String() == "y"}, nil
		}
	case "esc":
		return Close{}, nil
	}
	return nil, nil
}

// Draw implements Dialog.
func (d *Confirm) Draw(s style.Styles, w, _ int) Content {
	w = min(w, usual)
	c := Content{Title: d.Title, Danger: d.Danger}
	for _, p := range d.Text {
		c.Lines = append(c.Lines, prose(p, w, s.Base)...)
	}
	c.Lines = append(c.Lines, "")
	if d.busy != "" {
		c.Lines = append(c.Lines, prose(d.busy, w, s.Base)...)
		return c
	}
	yes := d.On
	on, off := s.Glyphs.Focus+" ", "  " // the app's cursor before the answer under it, without colour too
	if yes {
		on, off = off, on
	}
	f := huh.NewConfirm().Affirmative(off + d.Yes).Negative(on + d.No).Value(&yes)
	f.WithButtonAlignment(0)
	f.WithTheme(s.Huh())
	f.WithKeyMap(huh.NewDefaultKeyMap())
	f.WithWidth(w)
	c.Lines = append(c.Lines, strings.Split(f.View(), "\n")...)
	c.Keys = []key.Binding{Key("←→", "choose"), Key("enter", "answer"), Key("y", lower(d.Yes)), Key("n", lower(d.No))}
	if d.Actions {
		c.Keys = []key.Binding{Key("←→", "choose"), Key("enter", lower(map[bool]string{true: d.Yes, false: d.No}[d.On])), Key("esc", "keep going")}
	}
	return c
}

func lower(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}

// sentence starts S with a capital letter, but for names, versions and file names that have none.
func sentence(s string) string {
	first, _, _ := strings.Cut(s, " ")
	if s == "" || strings.HasPrefix(s, "hao") || strings.HasPrefix(s, "macOS") || strings.ContainsAny(first, "0123456789/._") {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
