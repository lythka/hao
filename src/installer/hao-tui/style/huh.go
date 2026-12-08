package style

import (
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

// Huh maps the roles onto huh's styles: the accent for the selector and the focused title, muted descriptions, the
// accent fill for the focused button, errors in the error role. Settings and the erase question share it.
func (s Styles) Huh() huh.Theme {
	return huh.ThemeFunc(func(bool) *huh.Styles {
		t := huh.ThemeBase(true)
		if s.NoColor {
			return t
		}
		k, col := s.Tokens, lipgloss.Color
		f := &t.Focused
		f.Base = f.Base.BorderForeground(col(k.Accent))
		f.Title = f.Title.Foreground(col(k.Emphasis)).Bold(true)
		f.Description = f.Description.Foreground(col(k.Muted))
		f.SelectSelector = f.SelectSelector.Foreground(col(k.Accent))
		f.NextIndicator = f.NextIndicator.Foreground(col(k.Accent))
		f.PrevIndicator = f.PrevIndicator.Foreground(col(k.Accent))
		f.Option = f.Option.Foreground(col(k.Text))
		f.SelectedOption = f.SelectedOption.Foreground(col(k.Accent))
		f.UnselectedOption = f.UnselectedOption.Foreground(col(k.Text))
		f.FocusedButton = f.FocusedButton.Foreground(col(k.OnAccent)).Background(col(k.Accent))
		f.BlurredButton = f.BlurredButton.Foreground(col(k.Text)).Background(col(k.Overlay))
		f.ErrorIndicator = f.ErrorIndicator.Foreground(col(k.Error))
		f.ErrorMessage = f.ErrorMessage.Foreground(col(k.Error))
		f.TextInput.Prompt = f.TextInput.Prompt.Foreground(col(k.Accent))
		f.TextInput.Text = f.TextInput.Text.Foreground(col(k.Text))
		f.TextInput.Placeholder = f.TextInput.Placeholder.Foreground(col(k.Muted))
		f.TextInput.Cursor = f.TextInput.Cursor.Foreground(col(k.Accent))
		t.Blurred = t.Focused
		t.Blurred.Base = f.Base.BorderStyle(lipgloss.HiddenBorder())
		t.Blurred.Title = t.Blurred.Title.Foreground(col(k.Muted)).Bold(false)
		t.Blurred.SelectSelector = t.Blurred.SelectSelector.Foreground(col(k.Muted))
		t.Blurred.Option = t.Blurred.Option.Foreground(col(k.Muted))
		t.Group.Title, t.Group.Description = f.Title, f.Description
		return t
	})
}
