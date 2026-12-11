package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

func TestPlainWithOptions(t *testing.T) {
	plan := work.Plan{
		Title:  "Build test image",
		Layers: []work.Layer{{ID: "l1"}},
		Steps:  []work.Step{{ID: "step-a", Layer: "l1", Name: "Prepare inputs"}},
	}
	task := Task{
		Plan: plan,
		Done: Result{Title: "Image built"},
		Work: func(r *jobs.Run) error {
			return r.Step("step-a", func(_ context.Context, _ *work.Report) error { return nil })
		},
	}

	t.Run("quiet omits step lines", func(t *testing.T) {
		var buf bytes.Buffer
		out := PlainWithOptions(context.Background(), &buf, task, PlainOptions{Quiet: true})
		if out.Err != nil {
			t.Fatalf("unexpected error: %v", out.Err)
		}
		got := buf.String()
		if strings.Contains(got, "Prepare inputs") {
			t.Errorf("quiet output should omit step lines, got:\n%s", got)
		}
		if !strings.Contains(got, "Image built.") {
			t.Errorf("quiet output should still include final card, got:\n%s", got)
		}
	})

	t.Run("verbose emits step start", func(t *testing.T) {
		var buf bytes.Buffer
		out := PlainWithOptions(context.Background(), &buf, task, PlainOptions{Verbose: true})
		if out.Err != nil {
			t.Fatalf("unexpected error: %v", out.Err)
		}
		got := buf.String()
		if !strings.Contains(got, "Prepare inputs...") {
			t.Errorf("verbose output should include step start line, got:\n%s", got)
		}
	})

	t.Run("json emits structured events", func(t *testing.T) {
		var buf bytes.Buffer
		out := PlainWithOptions(context.Background(), &buf, task, PlainOptions{JSON: true, Verbose: true})
		if out.Err != nil {
			t.Fatalf("unexpected error: %v", out.Err)
		}
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) < 3 {
			t.Fatalf("expected >=3 JSON lines, got %d:\n%s", len(lines), buf.String())
		}
		seen := map[string]bool{}
		for _, l := range lines {
			var row map[string]any
			if err := json.Unmarshal([]byte(l), &row); err != nil {
				t.Fatalf("invalid JSON line %q: %v", l, err)
			}
			if ev, ok := row["ev"].(string); ok {
				seen[ev] = true
			}
		}
		for _, want := range []string{"run.start", "step.start", "step", "run.end"} {
			if !seen[want] {
				t.Errorf("missing JSON event %q in:\n%s", want, buf.String())
			}
		}
	})
}
