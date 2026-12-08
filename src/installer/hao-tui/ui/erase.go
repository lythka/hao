package ui

import (
	"errors"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// eraseDialog asks the user to type the drive's name, as installer.py's confirm does: nothing short of the exact
// name erases it. It is a huh form (an input that validates on enter) and the only amber thing on the screen.
type eraseDialog struct {
	drive engine.Drive
	form  *huh.Form
	typed string
}

type eraseResult int

const (
	eraseNone eraseResult = iota
	eraseCancel
	eraseConfirm
)

func newEraseDialog(d engine.Drive, s style.Styles, accessible bool) *eraseDialog {
	e := &eraseDialog{drive: d}
	in := huh.NewInput().Title("Type " + d.ID + " to erase it").Placeholder(d.ID).CharLimit(16).Value(&e.typed).
		Validate(func(v string) error {
			if engine.Normalize(v) != d.ID {
				return errors.New("type " + d.ID + " exactly to erase it, or esc to go back")
			}
			return nil
		})
	note := huh.NewNote().Title("Erase " + d.ID + "?").Description("Everything on " + d.Label() + " will be erased.")
	e.form = huh.NewForm(huh.NewGroup(note, in)).WithTheme(s.Huh()).WithAccessible(accessible)
	return e
}

func (e *eraseDialog) focus() tea.Cmd { return e.form.Init() }

func (e *eraseDialog) update(msg tea.Msg) tea.Cmd {
	m, cmd := e.form.Update(msg)
	e.form = m.(*huh.Form)
	return cmd
}

func (e *eraseDialog) key(msg tea.KeyPressMsg) (eraseResult, tea.Cmd) {
	if msg.String() == "esc" {
		return eraseCancel, nil
	}
	cmd := e.update(msg)
	if e.done() {
		return eraseConfirm, nil
	}
	return eraseNone, cmd
}

// done reports a valid name submitted.
func (e *eraseDialog) done() bool { return e.form.State == huh.StateCompleted }
