package dialog

import (
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Typed asks for a text and accepts it only when Problem has nothing against it: the name of the drive to erase, of an image
// to delete, or a name for something new.
type Typed struct {
	Name    string // the dialog's ID
	Title   string
	Text    []string // paragraphs
	Label   string   // over the field
	Verb    string   // what enter does: "erase disk4"
	Danger  bool
	Problem func(string) string

	in      textinput.Model
	wrong   string
	busy    string
	refused []string
}

// NewTyped opens D with VALUE in the field and HINT shown while it is empty.
func NewTyped(d Typed, value, hint string) *Typed {
	d.in = input(hint, 100)
	d.in.SetValue(value)
	d.in.CursorEnd()
	return &d
}

// ID implements Dialog.
func (d *Typed) ID() string { return d.Name }

// Busy says what is done with the accepted text. Until Refuse or the end of the dialog it takes no keys.
func (d *Typed) Busy(text string) { d.busy = text }

// Refuse says why the accepted text cannot be used. There is nothing left to do here but close it.
func (d *Typed) Refuse(lines ...string) { d.busy, d.refused = "", lines }

// Refused reports a text that was accepted and then could not be used.
func (d *Typed) Refused() bool { return d.refused != nil }

// Update implements Dialog.
func (d *Typed) Update(msg tea.Msg) (Action, tea.Cmd) {
	k, isKey := msg.(tea.KeyPressMsg)
	if isKey && d.refused != nil {
		if s := k.String(); s == "esc" || s == "enter" {
			return Close{}, nil
		}
		return nil, nil
	}
	if d.busy != "" || d.refused != nil {
		return nil, nil
	}
	if isKey {
		switch k.String() {
		case "esc":
			return Close{}, nil
		case "enter":
			if d.wrong = d.Problem(d.in.Value()); d.wrong != "" {
				return nil, nil
			}
			return Text{d.in.Value()}, nil
		}
	}
	was := d.in.Value()
	var cmd tea.Cmd
	d.in, cmd = d.in.Update(msg)
	if d.in.Value() != was {
		d.wrong = ""
	}
	return nil, cmd
}

// Draw implements Dialog.
func (d *Typed) Draw(s style.Styles, w, _ int) Content {
	w = min(w, usual)
	c := Content{Title: d.Title, Danger: d.Danger}
	if d.refused != nil {
		for i, l := range d.refused {
			st := s.Base
			if i == 0 {
				st = s.Error
			}
			c.Lines = append(c.Lines, prose(l, w, st)...)
		}
		c.Keys = []key.Binding{Key("esc", "go back")}
		return c
	}
	for _, p := range d.Text {
		c.Lines = append(c.Lines, prose(p, w, s.Base)...)
	}
	c.Lines = append(c.Lines, "", s.Title.Render(d.Label))
	view, cur := field(&d.in, s, w, len(c.Lines))
	c.Lines = append(c.Lines, view)
	switch {
	case d.busy != "":
		c.Lines = append(c.Lines, s.Muted.Render(d.busy))
		return c
	case d.wrong != "":
		c.Lines = append(c.Lines, prose(d.wrong, w, s.Error)...)
	default:
		c.Lines = append(c.Lines, "") // the row a message takes, so the box does not move
	}
	c.Cursor = cur
	c.Keys = []key.Binding{Key("enter", d.Verb), Key("esc", "go back")}
	return c
}
