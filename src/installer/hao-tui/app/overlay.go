package app

import (
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Dialog is the app's modal box (style.Styles.Dialog): edge "" is the strong border.
func Dialog(c *Ctx, title string, lines []string, w int, edge string) string {
	if edge == "" {
		return c.S.Dialog(title, lines, w)
	}
	return c.S.Dialog(title, lines, w, edge)
}

// Compose lays DIALOG over BASE (a w×h screen) centred, with its canvas ring (style.Styles.Compose).
func Compose(c *Ctx, base, dialog string, w, h int) string { return c.S.Compose(base, dialog, w, h) }

// ComposeAt is Compose with the box's top-left corner at x, y.
func ComposeAt(c *Ctx, base, dialog string, w, h, x, y int) string {
	return c.S.ComposeAt(base, dialog, w, h, x, y)
}

// center places a styled line in the middle of w cells (lipgloss.PlaceHorizontal on the ground).
func center(line string, w int, ground lipgloss.Style) string {
	return lipgloss.PlaceHorizontal(w, lipgloss.Center, ansi.Truncate(line, w, "…"), lipgloss.WithWhitespaceStyle(ground))
}
