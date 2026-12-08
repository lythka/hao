package tui

import (
	"io"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// However the program ends, Run returns after the job has cleaned up.
func TestRunWaitsForTheJob(t *testing.T) {
	for name, end := range map[string]func(p *UI){
		"SIGHUP":            func(*UI) { _ = syscall.Kill(syscall.Getpid(), syscall.SIGHUP) },
		"SIGTERM":           func(*UI) { _ = syscall.Kill(syscall.Getpid(), syscall.SIGTERM) },
		"a fault in a view": func(*UI) { panic("a fault") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.gate = make(chan struct{})
			in, keep := io.Pipe()
			defer keep.Close()
			began := false
			// The filter sees every message first: it starts a job on the first drives, and ends the program on the first events.
			filter := func(m tea.Model, msg tea.Msg) tea.Msg {
				ui := m.(*UI)
				switch msg.(type) {
				case drivesMsg:
					if !began {
						began = true
						return tea.BatchMsg{ui.begin(f.Make(Choices{}, work.Target{}), pageMake)}
					}
				case eventsMsg:
					if !ui.leaving && len(ui.run.board.Steps("")) > 0 && ui.run.first() == "" {
						end(ui)
					}
				}
				return msg
			}
			type result struct {
				o   Outcome
				err error
			}
			over := make(chan result, 1)
			go func() {
				o, err := Run(t.Context(), options(f), tea.WithInput(in), tea.WithOutput(io.Discard), tea.WithWindowSize(120, 40), tea.WithFilter(filter))
				over <- result{o, err}
			}()
			select {
			case r := <-over:
				if !f.cleaned || !r.o.Stopped {
					t.Fatalf("cleaned %v, %+v, %v", f.cleaned, r.o, r.err)
				}
				if r.err == nil && name == "a fault in a view" {
					t.Error("the fault is not reported")
				}
				if r.err != nil && name != "a fault in a view" {
					t.Error(r.err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("it never ended")
			}
		})
	}
}
