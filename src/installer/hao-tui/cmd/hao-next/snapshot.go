package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/replay"
)

// snapFlags say which moment of the app is printed.
type snapFlags struct {
	size, press string
	at          float64
}

// print draws one frame. A run in it keeps the real run's pace on a clock of its own, so its numbers are the real ones.
func (f snapFlags) print(ctx context.Context, w io.Writer, o tui.Options, d demo) error {
	var width, height int
	if _, err := fmt.Sscanf(strings.ToLower(f.size), "%dx%d", &width, &height); err != nil || width < 1 || height < 1 {
		exitCode = exitUsage
		return errors.New("--snapshot wants WxH, for example 156x41")
	}
	began := time.Date(2026, 12, 2, 18, 14, 2, 0, time.UTC)
	now := began
	o.Now, o.Motion, o.Splash = func() time.Time { return now }, false, false
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	m := tui.New(ctx, o)
	s := snapper{m: m, ctx: ctx}
	s.update(tea.WindowSizeMsg{Width: width, Height: height})
	s.run(m.Init())
	if f.at >= 0 {
		drives, err := d.Drives(ctx)
		if err != nil {
			return err
		}
		c := tui.Choices{Mac: d.Macs()[0]}
		for _, x := range drives {
			if x.Refusal == "" && !x.Own {
				c.Drive = x
				break
			}
		}
		b, err := d.Brief(ctx, c)
		if err != nil {
			return err
		}
		t := d.Make(c, b.Target)
		events := replay.Events(t.Plan, d.run, began, f.at)
		now = last(events)
		m.Show(t, events)
	}
	for _, k := range strings.Split(f.press, ",") {
		for _, msg := range keys(strings.TrimSpace(k)) {
			s.update(msg)
		}
	}
	text := m.View().Content
	if o.NoColor { // bold and reverse are gone too: what is left is what every terminal shows
		text = ansi.Strip(text)
	}
	_, err := fmt.Fprintln(w, text)
	return err
}

// last is when the newest of EVENTS happened.
func last(events []work.Event) time.Time {
	var b work.Board
	for _, e := range events {
		b.Apply(e)
	}
	return b.At
}

// snapper runs the app's commands until none is left that answers soon.
type snapper struct {
	m   *tui.UI
	ctx context.Context
}

func (s snapper) update(msg tea.Msg) {
	_, cmd := s.m.Update(msg)
	s.run(cmd)
}

func (s snapper) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	got := make(chan tea.Msg, 1)
	go func() { got <- cmd() }()
	select {
	case msg := <-got:
		if b, ok := msg.(tea.BatchMsg); ok {
			for _, c := range b {
				s.run(c)
			}
			return
		}
		if msg != nil {
			s.update(msg)
		}
	case <-time.After(150 * time.Millisecond): // a tick, or a job that goes on
	case <-s.ctx.Done():
	}
}

// keys is one --press word as key presses: a key's name, or =TEXT.
func keys(k string) []tea.Msg {
	named := map[string]tea.Key{"enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape}, "up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown},
		"tab": {Code: tea.KeyTab}, "shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift}, "space": {Code: tea.KeySpace, Text: " "}, "left": {Code: tea.KeyLeft},
		"right": {Code: tea.KeyRight}, "ctrl+k": {Code: 'k', Mod: tea.ModCtrl}, "ctrl+c": {Code: 'c', Mod: tea.ModCtrl}}
	if key, ok := named[k]; ok {
		return []tea.Msg{tea.KeyPressMsg(key)}
	}
	var out []tea.Msg
	for _, r := range strings.TrimPrefix(k, "=") {
		out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return out
}
