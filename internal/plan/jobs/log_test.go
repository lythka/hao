package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lythka/hao/internal/core/work"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheLogFileHoldsHowAJobEnded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Logs", "hao")
	l, err := NewLogFile(dir, "create-installer", []string{"make"}, map[string]any{"release": "v9"})
	if err != nil {
		t.Fatal(err)
	}
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: "a", Layer: "l"}, {ID: "b", Layer: "l"}}}
	j := Begin(t.Context(), plan, func(r *Run) error {
		r.Keep(l)
		if err := r.Step("a", func(_ context.Context, rep *work.Report) error {
			for i := range logLines + 10 {
				rep.Log(work.Info, fmt.Sprintf("line %d", i))
			}
			secret, err := r.Password(r.Context(), "why", "")
			if string(secret) != "hunter2" {
				t.Error("no password")
			}
			return err
		}); err != nil {
			return err
		}
		return r.Step("b", func(context.Context, *work.Report) error {
			return &work.Stop{What: "it broke", Why: "a reason", Err: errors.New("the cause")}
		})
	})
	for batch := range j.Events() {
		for _, e := range batch {
			if a, ok := e.(*work.Ask); ok {
				a.Answer([]byte("hunter2"))
			}
		}
	}
	_ = j.Wait()
	b, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Command string
		Hao     map[string]string
		Events  []map[string]any
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	last := doc.Events[len(doc.Events)-1]
	if doc.Command != "create-installer" || doc.Hao["release"] != "v9" || last["ev"] != "run.end" || last["ok"] != false || last["what"] != "it broke" || last["cause"] != "the cause" {
		t.Errorf("%v %v", doc.Hao, last)
	}
	text := string(b)
	if strings.Contains(text, "hunter2") {
		t.Error("the password is in the log")
	}
	if strings.Contains(text, `"line 0"`) || !strings.Contains(text, fmt.Sprintf("line %d", logLines+9)) || len(b) > 4<<20 {
		t.Errorf("not the last %d lines, in %d bytes", logLines, len(b))
	}
	if st, err := os.Stat(l.Path()); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 1 {
		t.Errorf("left %v", left)
	}
}
