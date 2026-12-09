package cacherebuild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// TestRealRebuild rebuilds a real family through the worker API. It runs only when asked: HAO_CACHE_REBUILD names a
// JSON file {"request": Request, "spec": the release's cache-rebuild spec file, "out": a new folder}. It takes about
// eight minutes and 30 GB. The record of the run (every message, every phase the step showed with the second it
// began, the family's checksums) is written beside the folder as OUT.record.json.
//
// With "stopat": a phase's id, the rebuild is stopped when that phase begins: the test then says how long the worker
// took to end, whether it had to be killed, and what it left in the folder.
func TestRealRebuild(t *testing.T) {
	path := os.Getenv("HAO_CACHE_REBUILD")
	if path == "" {
		t.Skip("HAO_CACHE_REBUILD is not set")
	}
	var asked struct {
		Request Request
		Spec    string
		Out     string
		StopAt  string
	}
	text, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(text, &asked)
	}
	if err != nil {
		t.Fatal(err)
	}
	var spec struct{ Files map[string]string }
	if text, err = os.ReadFile(asked.Spec); err == nil {
		err = json.Unmarshal(text, &spec)
	}
	if err != nil || len(spec.Files) == 0 {
		t.Fatalf("the spec: %v", err)
	}
	if err := os.Mkdir(asked.Out, 0o700); err != nil {
		t.Fatal(err)
	}
	top, err := workertest.Top()
	if err != nil {
		t.Fatal(err)
	}
	python, err := filepath.EvalSymlinks("/Library/Frameworks/Python.framework/Versions/3.14/bin/python3.14")
	if err != nil {
		t.Fatal(err)
	}
	w := Layer(python, workertest.SHA256(python), top, spec.Files)
	w.Trace = &worker.Trace{}
	began := time.Now()
	var res *worker.Result
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	if asked.StopAt != "" {
		var stopped time.Time
		w.Trace.Each = func(line string) {
			if strings.HasPrefix(line, `{"at":"`+asked.StopAt+`"`) {
				stopped = time.Now()
				cancel(errors.New("the test stopped it"))
			}
		}
		_, err := workertest.Step(ctx, func(ctx context.Context, rep *work.Report) error {
			_, err := w.Run(ctx, rep, asked.Request, asked.Out)
			return err
		})
		left, _ := os.ReadDir(asked.Out)
		var names []string
		for _, e := range left {
			names = append(names, e.Name())
		}
		fmt.Printf("stopped at %s after %.0f s: the worker ended %.1f s later (killed: %v, exit %d); last message %s; left in the folder: %v; %v\n",
			asked.StopAt, stopped.Sub(began).Seconds(), time.Since(stopped).Seconds(), w.Trace.Killed, w.Trace.Exit,
			w.Trace.Lines[len(w.Trace.Lines)-1], names, err)
		if stopped.IsZero() || w.Trace.Killed || len(names) != 0 {
			t.Errorf("the rebuild did not stop cleanly in its time")
		}
		return
	}
	ran, err := workertest.Step(ctx, func(ctx context.Context, rep *work.Report) (err error) {
		res, err = w.Run(ctx, rep, asked.Request, asked.Out)
		return err
	})
	type shown struct {
		Second   float64
		Phase    string
		Fraction float64
	}
	record := struct {
		Seconds  float64
		Err      string
		Messages []string
		Shown    []shown
		Files    []worker.File
		Log      []string
	}{Seconds: time.Since(began).Seconds(), Messages: w.Trace.Lines, Log: ran.Log}
	last := 0.0
	for _, e := range ran.Events {
		if p, ok := e.(work.Progress); ok {
			if n := len(record.Shown); n == 0 || record.Shown[n-1].Phase != p.Phase {
				record.Shown = append(record.Shown, shown{p.At.Sub(began).Seconds(), p.Phase, p.Fraction})
			}
			if p.Fraction < last {
				t.Errorf("the fraction went back from %v to %v", last, p.Fraction)
			}
			last = p.Fraction
		}
	}
	if err != nil {
		record.Err = err.Error()
	}
	if res != nil {
		record.Files = res.Files
	}
	out, _ := json.MarshalIndent(record, "", " ")
	if werr := os.WriteFile(asked.Out+".record.json", out, 0o644); werr != nil {
		t.Error(werr)
	}
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(ran.Log[max(0, len(ran.Log)-15):], "\n"))
	}
	// Worker.Want has compared every pinned file already; said once more here, file by file.
	got := map[string]string{}
	for _, f := range res.Files {
		got[strings.TrimPrefix(f.Path, "family/")] = f.SHA256
	}
	var names []string
	for name := range spec.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	same := 0
	for _, name := range names {
		if got[name] != spec.Files[name] {
			t.Errorf("%s: %s, the release pins %s", name, got[name], spec.Files[name])
		} else {
			same++
		}
	}
	fmt.Printf("%d of %d pinned files are byte for byte the release's; %d files in the family; %d messages; %.0f s\n",
		same, len(names), len(res.Files), len(w.Trace.Lines), record.Seconds)
}
