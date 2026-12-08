package tui

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	tea "charm.land/bubbletea/v2"
)

// Run is the app in the terminal, from its first frame to the end of its job. However the screen ends (a key, a signal, a
// closed window, a fault in it), Run returns only when the job has stopped and cleaned up.
func Run(ctx context.Context, o Options, opts ...tea.ProgramOption) (Outcome, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := New(ctx, o)
	// Bubble Tea ends the program at once on a signal. Here the model gets it, so the job is stopped first.
	p := tea.NewProgram(m, append([]tea.ProgramOption{tea.WithoutSignalHandler()}, opts...)...)
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sig)
	over := make(chan struct{})
	defer close(over)
	go func() {
		for {
			select {
			case <-sig:
				p.Send(HangupMsg{})
			case <-over:
				return
			}
		}
	}()
	_, err := p.Run()
	if job := m.Job(); job != nil {
		job.Stop()
		m.outcome = Outcome{Ran: true, Stopped: true, Err: job.Wait()}
	}
	if errors.Is(err, tea.ErrInterrupted) || errors.Is(err, tea.ErrProgramKilled) && !errors.Is(err, tea.ErrProgramPanic) {
		err = nil
	}
	return m.Outcome(), err
}
