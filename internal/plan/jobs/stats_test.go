package jobs

import (
	"context"
	"encoding/json"
	"github.com/lythka/hao/internal/core/work"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStepAndSpanMetricsAreLogged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	l, err := NewLogFile(dir, "build-image", []string{"test"}, map[string]any{"test": true})
	if err != nil {
		t.Fatal(err)
	}
	plan := work.Plan{
		Layers: []work.Layer{{ID: "l"}},
		Steps:  []work.Step{{ID: "work", Layer: "l"}},
	}
	tmp := t.TempDir()
	j := Begin(t.Context(), plan, func(r *Run) error {
		r.Keep(l)
		return r.Step("work", func(ctx context.Context, rep *work.Report) error {
			return rep.Span("child-work", func() error {
				// Spawn a real subprocess that writes a small file and burns brief CPU so child accounting is exercised.
				out := filepath.Join(tmp, "blob")
				rep.Phase("writing", 1<<20)
				rep.Add(1 << 20)
				cmd := exec.CommandContext(ctx, "/bin/dd", "if=/dev/zero", "of="+out, "bs=65536", "count=16")
				if err := cmd.Run(); err != nil {
					return err
				}
				return nil
			})
		})
	})
	var gotEnd *work.End
	var gotSpan *work.Span
	for batch := range j.Events() {
		for _, ev := range batch {
			switch e := ev.(type) {
			case work.End:
				cp := e
				gotEnd = &cp
			case work.Span:
				cp := e
				gotSpan = &cp
			}
		}
	}
	if err := j.Wait(); err != nil {
		t.Fatal(err)
	}
	if gotEnd == nil || gotEnd.Metrics == nil {
		t.Fatalf("missing End.Metrics: %+v", gotEnd)
	}
	if gotEnd.Metrics.PeakMem == 0 || gotEnd.Metrics.PeakThreads < 1 {
		t.Errorf("unexpected step metrics: %+v", gotEnd.Metrics)
	}
	if gotEnd.Metrics.ReportBytes != 1<<20 {
		t.Errorf("ReportBytes = %d, want %d", gotEnd.Metrics.ReportBytes, 1<<20)
	}
	if gotSpan == nil || gotSpan.Substep != "child-work" || gotSpan.Metrics == nil {
		t.Fatalf("missing Span or Metrics: %+v", gotSpan)
	}

	b, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	foundSpan, foundEndMetrics := false, false
	for _, ev := range doc.Events {
		if ev["ev"] == "span" && ev["substep"] == "child-work" && ev["metrics"] != nil {
			foundSpan = true
		}
		if ev["ev"] == "step.end" && ev["step"] == "work" && ev["metrics"] != nil {
			foundEndMetrics = true
		}
	}
	if !foundSpan || !foundEndMetrics {
		t.Fatalf("log missing span (%v) or step.end metrics (%v)", foundSpan, foundEndMetrics)
	}
}

func TestRecordSpanForwardsExternalMetrics(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	l, err := NewLogFile(dir, "build-image", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: "assemble", Layer: "l"}}}
	j := Begin(t.Context(), plan, func(r *Run) error {
		r.Keep(l)
		return r.Step("assemble", func(_ context.Context, rep *work.Report) error {
			now := time.Now()
			rep.RecordSpan(work.Span{
				Substep: "layout",
				State:   work.Done,
				Start:   now.Add(-2 * time.Second),
				At:      now,
				Metrics: &work.Metrics{WallSec: 2.0, CPUUserSec: 0.4, PeakMem: 12345678, PeakThreads: 6},
			})
			return nil
		})
	})
	for range j.Events() {
	}
	if err := j.Wait(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, ev := range doc.Events {
		if ev["ev"] == "span" && ev["step"] == "assemble" && ev["substep"] == "layout" {
			return
		}
	}
	t.Fatalf("recorded span not found in log: %s", string(b))
}

func BenchmarkOpenFinishSpan(b *testing.B) {
	s := newProcSampler()
	defer s.close()
	b.ResetTimer()
	for b.Loop() {
		now := time.Now()
		sp := s.openSpan(now)
		_ = sp.finish(now, 0)
	}
}
