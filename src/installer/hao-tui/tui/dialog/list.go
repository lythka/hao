package dialog

import (
	"fmt"
	"io"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

// Item is one row of a List.
type Item struct {
	ID, Title string
	Hint      string   // at the right: its key, or a note
	Swatch    []string // colours drawn before the title
}

// FilterValue implements list.Item.
func (i Item) FilterValue() string { return i.Title }

// List offers items to choose one: the commands, with a field that filters them, or the themes.
type List struct {
	Name, Title, Verb string
	l                 list.Model
	filter            bool
	was               string // the item under the cursor, to report moves
}

// NewList opens ITEMS with the cursor on AT. FILTER gives the keys to the filter from the start.
func NewList(name, title, verb string, items []Item, at string, filter bool) *List {
	rows := make([]list.Item, len(items))
	on := 0
	for i, it := range items {
		rows[i] = it
		if it.ID == at {
			on = i
		}
	}
	d := &List{Name: name, Title: title, Verb: verb, filter: filter, was: at}
	d.l = list.New(rows, rowDelegate{}, usual, len(items))
	d.l.SetShowTitle(false)
	d.l.SetShowHelp(false)
	d.l.SetShowStatusBar(false)
	d.l.SetShowPagination(false)
	d.l.SetFilteringEnabled(filter)
	d.l.DisableQuitKeybindings()
	d.l.Select(on)
	if filter {
		d.l.SetFilterText("") // everything matches until something is typed
		d.l.SetFilterState(list.Filtering)
		d.l.FilterInput.Prompt = "> "
		d.l.FilterInput.Placeholder = "type to find a setting or a page"
		d.l.FilterInput.SetVirtualCursor(false)
		d.l.FilterInput.Focus()
	}
	return d
}

// ID implements Dialog.
func (d *List) ID() string { return d.Name }

func (d *List) item() string {
	if it, ok := d.l.SelectedItem().(Item); ok {
		return it.ID
	}
	return ""
}

// Update implements Dialog.
func (d *List) Update(msg tea.Msg) (Action, tea.Cmd) {
	var cmd tea.Cmd
	k, isKey := msg.(tea.KeyPressMsg)
	switch {
	case isKey && k.String() == "esc":
		return Close{}, nil
	case isKey && k.String() == "enter":
		if id := d.item(); id != "" {
			return Chose{id}, nil
		}
		return nil, nil
	case isKey && (k.String() == "up" || k.String() == "ctrl+p"): // also while the filter has the other keys
		d.l.CursorUp()
	case isKey && (k.String() == "down" || k.String() == "ctrl+n"):
		d.l.CursorDown()
	default:
		before := d.l.FilterValue()
		d.l, cmd = d.l.Update(msg)
		if text := d.l.FilterValue(); text != before { // filtered now, not a message later: enter may be the next key
			at := d.l.FilterInput.Position()
			d.l.SetFilterText(text)
			d.l.SetFilterState(list.Filtering)
			d.l.FilterInput.Focus()
			d.l.FilterInput.SetCursor(at)
			d.l.ResetSelected()
			cmd = nil
		}
	}
	if now := d.item(); now != d.was {
		d.was = now
		return Moved{now}, cmd
	}
	return nil, cmd
}

// Draw implements Dialog.
func (d *List) Draw(s style.Styles, w, h int) Content {
	w = min(w, usual)
	head := 0
	if d.filter {
		head = 2 // the field and the row under it
	}
	d.l.SetDelegate(rowDelegate{s})
	st := list.DefaultStyles(true)
	one := textinput.StyleState{Text: s.Base, Placeholder: s.Muted, Prompt: s.Focus, Suggestion: s.Muted}
	st.Filter = textinput.Styles{Focused: one, Blurred: one}
	st.TitleBar = lipgloss.NewStyle().PaddingBottom(1)
	st.NoItems = s.Muted
	d.l.Styles = st
	d.l.FilterInput.SetStyles(st.Filter)
	d.l.SetSize(w, min(h, len(d.l.Items())+head))
	c := Content{Title: d.Title, Lines: strings.Split(d.l.View(), "\n")}
	if d.filter && len(d.l.VisibleItems()) == 0 {
		c.Lines = append(c.Lines[:head:head], s.Muted.Render("Nothing is called that"))
	}
	if d.filter {
		c.Cursor = d.l.FilterInput.Cursor()
	}
	c.Keys = []key.Binding{Key("↑↓", "move"), Key("enter", d.Verb), Key("esc", "close")}
	return c
}

type rowDelegate struct{ s style.Styles }

func (rowDelegate) Height() int                         { return 1 }
func (rowDelegate) Spacing() int                        { return 0 }
func (rowDelegate) Update(tea.Msg, *list.Model) tea.Cmd { return nil }

func (r rowDelegate) Render(w io.Writer, m list.Model, i int, it list.Item) {
	s, item := r.s, it.(Item)
	text, hint, mark := s.Base, s.Muted, " "
	if i == m.Index() {
		text, mark = s.Selected, s.Focus.Render(s.Glyphs.Focus)
		hint = s.Muted.Inherit(text).Background(text.GetBackground())
	}
	title := text.Render(item.Title)
	if hit := m.MatchesForItem(i); len(hit) > 0 {
		title = lipgloss.StyleRunes(item.Title, hit, text.Underline(true), text)
	}
	if len(item.Swatch) > 0 && !s.NoColor {
		sw := ""
		for _, c := range item.Swatch {
			sw += lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Background(text.GetBackground()).Render("■")
		}
		title = sw + text.Render(" ") + title
	}
	gap := m.Width() - 3 - ansi.StringWidth(title) - ansi.StringWidth(item.Hint)
	fmt.Fprint(w, mark+text.Render(" ")+title+text.Render(strings.Repeat(" ", max(1, gap)))+hint.Render(item.Hint)+text.Render(" "))
}
