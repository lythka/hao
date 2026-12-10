package style

import (
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

// Huh maps the roles onto huh's styles. A question looks like every other list: the cursor is the app's own mark
// (Glyphs.Focus, bright and bold) before the chosen answer, and huh's bar at the left of a focused field is gone, so
// there is one cursor and one mark for it. While the field does not have the keys it shows no cursor at all. Nothing
// here is the accent: that is the one key of the step's main action.
func (s Styles) Huh() huh.Theme {
	return huh.ThemeFunc(func(bool) *huh.Styles {
		t := huh.ThemeBase(true)
		f := &t.Focused
		f.Base = lipgloss.NewStyle()
		f.Card = f.Base
		f.SelectSelector = lipgloss.NewStyle().Bold(true).SetString(s.Glyphs.Focus + " ")
		f.SelectedOption = lipgloss.NewStyle().Bold(true)
		f.FocusedButton = f.FocusedButton.Bold(true).Reverse(s.NoColor)
		if !s.NoColor {
			k, col := s.Tokens, lipgloss.Color
			f.Title = f.Title.Foreground(col(k.Emphasis)).Bold(true)
			f.Description = f.Description.Foreground(col(k.Muted))
			f.SelectSelector = f.SelectSelector.Foreground(col(k.Focus))
			f.NextIndicator = f.NextIndicator.Foreground(col(k.Muted))
			f.PrevIndicator = f.PrevIndicator.Foreground(col(k.Muted))
			f.Option = f.Option.Foreground(col(k.Text))
			f.SelectedOption = f.SelectedOption.Foreground(col(k.Emphasis))
			f.UnselectedOption = f.UnselectedOption.Foreground(col(k.Text))
			f.FocusedButton = f.FocusedButton.Foreground(col(k.OnSelection)).Background(col(k.Selection))
			f.BlurredButton = f.BlurredButton.Foreground(col(k.Text)).Background(col(k.BG))
			f.ErrorIndicator = f.ErrorIndicator.Foreground(col(k.Error))
			f.ErrorMessage = f.ErrorMessage.Foreground(col(k.Error))
			f.TextInput.Prompt = f.TextInput.Prompt.Foreground(col(k.Focus))
			f.TextInput.Text = f.TextInput.Text.Foreground(col(k.Text))
			f.TextInput.Placeholder = f.TextInput.Placeholder.Foreground(col(k.Muted))
			f.TextInput.Cursor = f.TextInput.Cursor.Foreground(col(k.Focus))
		}
		t.Blurred = *f
		b := &t.Blurred
		b.SelectSelector = lipgloss.NewStyle().SetString("  ")
		b.NextIndicator, b.PrevIndicator = lipgloss.NewStyle(), lipgloss.NewStyle()
		b.SelectedOption = lipgloss.NewStyle()
		if !s.NoColor {
			k, col := s.Tokens, lipgloss.Color
			b.Title = b.Title.Foreground(col(k.Muted)).Bold(false)
			b.SelectedOption = b.SelectedOption.Foreground(col(k.Text))
			b.Option = b.Option.Foreground(col(k.Muted))
			b.UnselectedOption = b.UnselectedOption.Foreground(col(k.Muted))
		}
		t.Group.Title, t.Group.Description = f.Title, f.Description
		return t
	})
}
