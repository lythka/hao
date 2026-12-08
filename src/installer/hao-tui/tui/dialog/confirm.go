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

// Confirm is a yes or no question with the two answers as buttons. The cursor starts on No: enter alone changes nothing.
type Confirm struct {
	Name    string
	Title   string
	Text    []string
	Yes, No string // "Stop and quit", "Keep going"
	Danger  bool

	yes  bool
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
		d.yes = !d.yes
	case "enter":
		return Answer{d.yes}, nil
	case "y":
		return Answer{true}, nil
	case "n":
		return Answer{false}, nil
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
	yes := d.yes
	on, off := s.Glyphs.Expand+" ", "  " // the answer under the cursor, without colour too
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
