package dialog

import (
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// PasswordID is the password dialog's ID.
const PasswordID = "password"

// Password asks for the administrator password. The field shows dots, is emptied when it is submitted, and its text goes to
// Ask.Answer and nowhere else.
type Password struct {
	ask      *work.Ask
	in       textinput.Model
	checking bool
	empty    bool // enter was pressed on an empty field
}

// NewPassword opens the question A.
func NewPassword(a *work.Ask) *Password {
	d := &Password{}
	d.Again(a)
	return d
}

// Again asks A: the first time, and when the last answer was not accepted.
func (d *Password) Again(a *work.Ask) {
	d.ask, d.checking, d.empty = a, false, false
	d.clear()
}

func (d *Password) clear() {
	d.in = input("", 0) // a new field, not an emptied one: nothing of the old text stays behind it
	d.in.EchoMode = textinput.EchoPassword
	d.in.EchoCharacter = '*'
	d.in.KeyMap.AcceptSuggestion = key.NewBinding(key.WithDisabled())
}

// Asks reports whether the dialog still waits for an answer to A.
func (d *Password) Asks(a *work.Ask) bool { return d.ask == a && !d.checking }

// Checking reports an answer that was given and not yet accepted or refused.
func (d *Password) Checking() bool { return d.checking }

// ID implements Dialog.
func (d *Password) ID() string { return PasswordID }

// Update implements Dialog.
func (d *Password) Update(msg tea.Msg) (Action, tea.Cmd) {
	if d.checking {
		return nil, nil
	}
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc":
			d.clear()
			d.ask.Cancel()
			return Close{}, nil
		case "enter":
			if d.in.Value() == "" {
				d.empty = true
				return nil, nil
			}
			secret := []byte(d.in.Value())
			d.clear()
			d.checking, d.empty = true, false
			d.ask.Answer(secret)
			return nil, nil
		}
	}
	d.empty = false
	var cmd tea.Cmd
	d.in, cmd = d.in.Update(msg)
	return nil, cmd
}

// Draw implements Dialog.
func (d *Password) Draw(s style.Styles, w, _ int) Content {
	w = min(w, usual)
	c := Content{Title: d.ask.Title}
	c.Lines = append(prose("This is the password you use to log in to this Mac. "+d.ask.Text+".", w, s.Base), "", s.Title.Render("Password"))
	view, cur := field(&d.in, s, w, len(c.Lines))
	c.Lines = append(c.Lines, view)
	if d.checking {
		c.Lines = append(c.Lines, s.Muted.Render("Checking the password"))
		return c
	}
	switch {
	case d.empty:
		c.Lines = append(c.Lines, s.Error.Render("Type your password first"))
	case d.ask.Wrong != "":
		c.Lines = append(c.Lines, prose(sentence(d.ask.Wrong)+". Try again.", w, s.Error)...)
	default:
		c.Lines = append(c.Lines, "")
	}
	c.Cursor = cur
	c.Keys = []key.Binding{Key("enter", "continue"), Key("esc", "stop the job")}
	return c
}
