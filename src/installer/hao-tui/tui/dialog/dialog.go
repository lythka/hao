// Package dialog holds the app's questions and overlays: one stack, drawn last and first to get input. A dialog changes only
// itself; what its answer means is the model's business, which gets it as an Action.
package dialog

import (
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Dialog is one of them.
type Dialog interface {
	ID() string
	// Update takes a key, a paste or a message of the dialog's own control.
	Update(msg tea.Msg) (Action, tea.Cmd)
	// Draw is the dialog's content, at most W by H cells, on the overlay styles S.
	Draw(s style.Styles, w, h int) Content
}

// Content is what a dialog shows. The stack draws the box, the title and the keys.
type Content struct {
	Title  string
	Lines  []string
	Cursor *tea.Cursor // in Lines
	Keys   []key.Binding
	Danger bool // something is lost by going on: the edge says so
	Width  int  // of the content; 0: the usual
}

// Action is what a dialog wants the model to do; nil is nothing.
type Action any

// The actions.
type (
	// Close takes the dialog away without an answer.
	Close struct{}
	// Answer is a yes or no.
	Answer struct{ Yes bool }
	// Text is a text that was typed and is valid.
	Text struct{ Value string }
	// Chose is a list's item; Moved is the cursor on it.
	Chose struct{ Item string }
	Moved struct{ Item string }
)

// usual is the width of a question's content.
const usual = 64

// Stack is the open dialogs, the last on top.
type Stack struct{ open []Dialog }

// Push opens D. A dialog with the same ID is replaced.
func (st *Stack) Push(d Dialog) {
	st.Remove(d.ID())
	st.open = append(st.open, d)
}

// Remove closes the dialog ID.
func (st *Stack) Remove(id string) {
	for i, d := range st.open {
		if d.ID() == id {
			st.open = append(st.open[:i:i], st.open[i+1:]...)
			return
		}
	}
}

// Top is the dialog that has the keys, or nil.
func (st *Stack) Top() Dialog {
	if len(st.open) == 0 {
		return nil
	}
	return st.open[len(st.open)-1]
}

// Get is the open dialog ID, or nil.
func (st *Stack) Get(id string) Dialog {
	for _, d := range st.open {
		if d.ID() == id {
			return d
		}
	}
	return nil
}

// Draw lays the top dialog over BASE, a W by H screen. Only the top one is drawn: two boxes over each other are harder to
// read than one, and the one under it comes back when the top one closes.
func (st *Stack) Draw(base string, s style.Styles, w, h int) (string, *tea.Cursor) {
	if st.Top() == nil {
		return base, nil
	}
	b := st.place(s, w, h)
	return s.ComposeAt(base, b.box, w, h, b.x, b.y), b.Cursor
}

// KeyAt is the hint of the top dialog at a place of the window.
func (st *Stack) KeyAt(s style.Styles, w, h, x, y int) (key.Binding, bool) {
	b := st.place(s, w, h)
	if y != b.y+lipgloss.Height(b.box)-1-edge-above {
		return key.Binding{}, false
	}
	return KeyIn(s.OnOverlay(), b.Keys, b.inner, x-b.x-edge-pad)
}

const edge, pad, above = 1, 2, 1 // the box: an edge, two columns and one row of padding

type placed struct {
	Content
	box         string
	x, y, inner int
}

// place draws the top dialog's box and says where it is.
func (st *Stack) place(s style.Styles, w, h int) placed {
	d := st.Top()
	room := w - 2 - 2*(edge+pad)
	o := s.OnOverlay()
	c := d.Draw(o, min(room, 100), h-2-2*(edge+above)-4) // the title and the keys, each with a blank row
	inner := min(room, max(c.Width, usual))
	lines := append(append([]string{}, c.Lines...), "", Keys(o, c.Keys, inner))
	var colour []string
	if c.Danger {
		colour = []string{s.Tokens.Warning, s.Tokens.Error, s.Tokens.Warning}
	}
	title := ansi.Truncate(c.Title, inner, s.Glyphs.Ellipsis)
	box := s.Dialog(title, lines, inner+2*(edge+pad), colour...)
	x, y := max(1, (w-lipgloss.Width(box))/2), max(1, (h-lipgloss.Height(box))/2)
	if c.Cursor != nil {
		c.Cursor.X += x + edge + pad
		c.Cursor.Y += y + edge + above + 2
		c.Cursor.Color = o.Focus.GetForeground()
	}
	return placed{c, box, x, y, inner}
}

// Keys is a row of key hints, whole ones only: the last go first when the row is too short.
func Keys(s style.Styles, keys []key.Binding, w int) string {
	row, _ := hints(s, keys, w)
	return row
}

// hints is the row of KEYS that fits W cells, and how many of them it has.
func hints(s style.Styles, keys []key.Binding, w int) (string, int) {
	h := help.New()
	h.ShortSeparator = " " + s.Glyphs.Separator + " "
	h.Styles = help.Styles{ShortKey: s.Key, ShortDesc: s.Hint, ShortSeparator: s.Separator, FullKey: s.Key, FullDesc: s.Base, FullSeparator: s.Base}
	for n := len(keys); n > 0; n-- {
		if row := h.ShortHelpView(keys[:n]); ansi.StringWidth(row) <= w {
			return row, n
		}
	}
	return "", 0
}

// Fits reports a row of KEYS that is whole in W cells.
func Fits(s style.Styles, keys []key.Binding, w int) bool {
	_, n := hints(s, keys, w)
	return n == len(keys)
}

// sepW is the width of what is between two hints.
const sepW = 5

// KeyIn is the hint at column X of the row Keys draws.
func KeyIn(s style.Styles, keys []key.Binding, w, x int) (key.Binding, bool) {
	_, n := hints(s, keys, w)
	from := 0
	for i := range n {
		row, _ := hints(s, keys[:i+1], w)
		if to := ansi.StringWidth(row); x >= from && x < to {
			return keys[i], true
		} else {
			from = to + sepW
		}
	}
	return key.Binding{}, false
}

// Key is a binding with the words the hints show.
func Key(show, does string, keys ...string) key.Binding {
	if len(keys) == 0 {
		keys = []string{show}
	}
	return key.NewBinding(key.WithKeys(keys...), key.WithHelp(show, does))
}

// prose wraps TEXT to W cells in ST, without a last line of one word alone: the lines are made a little shorter until
// the last has company.
func prose(text string, w int, st lipgloss.Style) []string {
	lines := strings.Split(ansi.Wrap(text, max(1, w), ""), "\n")
	for n := w - 1; n >= w*3/4 && len(lines) > 1 && !strings.Contains(strings.TrimSpace(lines[len(lines)-1]), " "); n-- {
		lines = strings.Split(ansi.Wrap(text, max(1, n), ""), "\n")
	}
	var out []string
	for _, l := range lines {
		out = append(out, st.Render(l))
	}
	return out
}

// input is a text field that uses the terminal's own cursor, so it schedules no blinking.
func input(placeholder string, limit int) textinput.Model {
	in := textinput.New()
	in.Prompt = "> "
	in.Placeholder = placeholder
	in.CharLimit = limit
	in.SetVirtualCursor(false)
	in.Focus()
	return in
}

// field draws IN, W cells wide, with its cursor on row Y of the dialog's lines.
func field(in *textinput.Model, s style.Styles, w, y int) (string, *tea.Cursor) {
	one := textinput.StyleState{Text: s.Base, Placeholder: s.Muted, Prompt: s.Focus, Suggestion: s.Muted}
	in.SetStyles(textinput.Styles{Focused: one, Blurred: one})
	in.SetWidth(max(1, w-3))
	cur := in.Cursor()
	if cur != nil {
		cur.Y += y
	}
	return in.View(), cur
}
