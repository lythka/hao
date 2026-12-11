// Package engine is what hao does, without any screen: it reads this Mac and its drives, decides what may be
// erased, plans the installer and runs its steps. Every outside command goes through a Host, so tests answer
// them from tables and no test touches a disk.
package engine

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Host runs outside commands. Run returns stdout; a non-zero exit is an error that carries stderr.
type Host interface {
	Run(ctx context.Context, argv ...string) ([]byte, error)
}

// System runs commands on this Mac.
type System struct{}

// Run implements Host.
func (System) Run(ctx context.Context, argv ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), &CommandError{Argv: argv, Stderr: strings.TrimSpace(errb.String()), Err: err}
	}
	return out.Bytes(), nil
}

// CommandError is a command that did not succeed.
type CommandError struct {
	Argv   []string
	Stderr string
	Err    error
}

func (e *CommandError) Error() string {
	msg := strings.Join(e.Argv, " ") + ": " + e.Err.Error()
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

func (e *CommandError) Unwrap() error { return e.Err }

// Fake answers commands from a function; an unanswered command fails, so a test sees every command it causes.
type Fake struct {
	Answer func(argv []string) ([]byte, bool)
	Ran    [][]string
}

// Run implements Host.
func (f *Fake) Run(_ context.Context, argv ...string) ([]byte, error) {
	f.Ran = append(f.Ran, append([]string(nil), argv...))
	if f.Answer != nil {
		if out, ok := f.Answer(argv); ok {
			return out, nil
		}
	}
	return nil, &CommandError{Argv: argv, Err: fmt.Errorf("not answered by the fake")}
}
