package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/term"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// In a pipe (a test's standard input is none) no question can be answered: it is closed, and the job hears so.
func TestPlainClosesAQuestionInAPipe(t *testing.T) {
	plan := work.Plan{Title: "Asking", Layers: []work.Layer{{ID: "one"}}, Steps: []work.Step{{ID: "one", Layer: "one", Name: "Ask"}}}
	var got error
	task := Task{Plan: plan, Work: func(r *jobs.Run) error {
		return r.Step("one", func(ctx context.Context, _ *work.Report) error {
			_, got = r.Password(ctx, "hao assembles the image", "")
			return got
		})
	}}
	var out bytes.Buffer
	Plain(t.Context(), &out, task)
	if !errors.Is(got, work.ErrNotGiven) || !strings.Contains(out.String(), "Administrator password: hao cannot ask for it in a pipe") {
		t.Fatalf("answer %v; said:\n%s", got, out.String())
	}
}

// TestPlainAsksOnATerminal runs under a terminal only when HAO_PLAIN_TTY=1 says one is there (script -q /dev/null go
// test ... with the answers on its input): the password is read without echo and the yes as a word.
func TestPlainAsksOnATerminal(t *testing.T) {
	if os.Getenv("HAO_PLAIN_TTY") != "1" || !term.IsTerminal(os.Stdin.Fd()) {
		t.Skip("needs a terminal: HAO_PLAIN_TTY=1 under script(1)")
	}
	plan := work.Plan{Title: "Asking", Layers: []work.Layer{{ID: "one"}}, Steps: []work.Step{{ID: "one", Layer: "one", Name: "Ask"}}}
	var secret []byte
	var yes bool
	task := Task{Plan: plan, Work: func(r *jobs.Run) error {
		return r.Step("one", func(ctx context.Context, _ *work.Report) error {
			var err error
			if secret, err = r.Password(ctx, "hao assembles the image", ""); err != nil {
				return err
			}
			yes, err = r.Confirm(ctx, "Does the MacBook Pro show 123 456?", "")
			return err
		})
	}}
	var out bytes.Buffer
	Plain(t.Context(), &out, task)
	if string(secret) != "s3cret" || !yes || strings.Contains(out.String(), "s3cret") {
		t.Fatalf("password %q, yes %v; said:\n%s", secret, yes, out.String())
	}
	t.Logf("said:\n%s", out.String())
}
