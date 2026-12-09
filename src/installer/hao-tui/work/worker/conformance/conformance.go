// Package conformance is the one test every worker passes. It runs a worker, given by its path and a request it can
// do, the way the app does (work/worker) and checks the contract of src/worker/README.md: the hello and the plan,
// counts that fit the plan, one end for each case, stopping in each phase, a closed input, wrong requests, a folder it
// cannot write to, the same files from the same input, nothing written beside its folder and nothing left running.
//
//	go test ./work/worker/conformance -worker PATH -request FILE [-worker-args "..."]
package conformance

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// Subject is the worker to check.
type Subject struct {
	Path    string
	Args    []string       // only for a worker that is still a script
	Request map[string]any // a request it can do, without the folder
	// Grace stands in for the ten seconds a worker has to end, when it is not 0: the tests of this package use it, so
	// that a worker that never ends does not take ten seconds for each case.
	Grace time.Duration
	// Limit is how long one run may take before the test gives it up; 0 is an hour. No worker of ours takes that long.
	Limit time.Duration
}

// Finding is one way the worker does not keep the contract.
type Finding struct {
	Check   string // "run", "same again", "stop in write", "input closed", "wrong request", "cannot write"
	Problem string
}

func (f Finding) String() string { return f.Check + ": " + f.Problem }

// A check is all the cases of one worker.
type check struct {
	s        Subject
	dir      string
	sha      string
	phases   []worker.Phase
	findings []Finding
	n        int
}

func (c *check) found(name, format string, a ...any) {
	c.findings = append(c.findings, Finding{name, fmt.Sprintf(format, a...)})
}

// ran is one run of the worker.
type ran struct {
	res   *worker.Result
	err   error
	trace *worker.Trace
	out   string
}

// last is the run's last message, read.
func (r ran) last() worker.Message {
	if len(r.trace.Lines) == 0 {
		return nil
	}
	m, _ := worker.Parse([]byte(r.trace.Lines[len(r.trace.Lines)-1]))
	return m
}

// why is how a run failed, in the contract's terms.
func why(err error) string {
	var f *worker.Fault
	var s *worker.Stopped
	switch {
	case errors.As(err, &f):
		return "it broke the contract (" + f.Rule + "): " + f.Detail
	case errors.As(err, &s):
		return fmt.Sprintf("it stopped with %q %v", s.Code, s.Facts)
	case err == nil:
		return "it gave a result"
	}
	return err.Error()
}

const canary = "beside the folder"

// run runs the worker once in a new folder with REQUEST. STOP, when it is not nil, says at which message the run is
// stopped. MODE is the folder's mode. Whatever the case, the worker must have written nothing beside its folder.
func (c *check) run(ctx context.Context, name string, request any, stop func(line string) bool, mode os.FileMode) ran {
	c.n++
	parent := filepath.Join(c.dir, fmt.Sprintf("%02d", c.n))
	r := ran{trace: &worker.Trace{}, out: filepath.Join(parent, "out")}
	if err := errors.Join(os.MkdirAll(r.out, 0o755), os.WriteFile(filepath.Join(parent, "canary"), []byte(canary), 0o644), os.Chmod(r.out, mode)); err != nil {
		c.found(name, "the test could not make its folders: %v", err)
		r.err = err
		return r
	}
	defer os.Chmod(r.out, 0o755)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	limit := time.AfterFunc(cmp.Or(c.s.Limit, time.Hour), func() { cancel(errLimit) })
	defer limit.Stop()
	if stop != nil {
		r.trace.Each = func(line string) {
			if stop(line) {
				cancel(errStopped)
			}
		}
	}
	w := worker.Worker{Path: c.s.Path, SHA256: c.sha, Args: c.s.Args, Phases: c.phases, Grace: c.s.Grace, Trace: r.trace}
	_, r.err = workertest.Step(ctx, func(ctx context.Context, rep *work.Report) (err error) {
		r.res, err = w.Run(ctx, rep, request, r.out)
		return err
	})
	beside, _ := os.ReadDir(parent)
	var names []string
	for _, e := range beside {
		names = append(names, e.Name())
	}
	if text, _ := os.ReadFile(filepath.Join(parent, "canary")); string(text) != canary || !slices.Equal(names, []string{"canary", "out"}) {
		c.found(name, "it wrote beside its folder: the folder above holds %v", names)
	}
	return r
}

var (
	errStopped = errors.New("the test stopped the worker")
	errLimit   = errors.New("it gave no end in the time the test allows a run")
)

// request is the subject's request with more fields.
func (c *check) request(more map[string]any) map[string]any {
	r := maps.Clone(c.s.Request)
	if r == nil {
		r = map[string]any{}
	}
	maps.Copy(r, more)
	return r
}

// Check runs every case of the contract on S, in new folders below DIR, and returns what it found: nothing, for a
// worker that keeps the contract.
func Check(ctx context.Context, s Subject, dir string) []Finding {
	c := &check{s: s, dir: dir}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return []Finding{{"run", err.Error()}}
	}
	c.sha = workertest.SHA256(s.Path)
	_ = data

	// An app that knows none of its phases must refuse the plan. What the worker wrote until then is its hello and its
	// plan, from which the other cases take the phases.
	first := c.run(ctx, "plan", c.request(nil), nil, 0o755)
	var f *worker.Fault
	if !errors.As(first.err, &f) || f.Rule != "words" || len(first.trace.Lines) < 2 {
		c.found("plan", "no hello and plan came: %s", why(first.err))
		return c.findings
	}
	plan, _ := worker.Parse([]byte(first.trace.Lines[1]))
	for _, p := range plan.(worker.Plan) {
		c.phases = append(c.phases, worker.Phase{ID: p.ID, Doing: p.ID, Unit: p.Unit})
	}

	whole := c.run(ctx, "run", c.request(nil), nil, 0o755)
	if whole.err != nil {
		c.found("run", "%s", why(whole.err))
		return c.findings
	}
	again := c.run(ctx, "same again", c.request(nil), nil, 0o755)
	if again.err != nil {
		c.found("same again", "%s", why(again.err))
	} else if !reflect.DeepEqual(whole.res, again.res) {
		c.found("same again", "the same request gave other files or counts: %+v, then %+v", whole.res, again.res)
	}

	// Stopped in any phase, and before its first, it ends by itself in its time: with the stop "stopped", or with its
	// result when it was faster than the stop.
	stopped := func(name string, r ran) {
		switch end := r.last().(type) {
		case *worker.Result:
		case *worker.Stopped:
			if end.Code != "stopped" {
				c.found(name, "its input closed and it stopped with %q, not \"stopped\"", end.Code)
			}
		default:
			c.found(name, "its input closed and it gave no end")
		}
		switch {
		case r.trace.Fault != nil:
			c.found(name, "it broke the contract (%s): %s", r.trace.Fault.Rule, r.trace.Fault.Detail)
		case r.trace.Killed:
			c.found(name, "it did not end in its time after its input closed, and was killed")
		case !errors.Is(r.err, errStopped) && r.err != nil:
			c.found(name, "%s", why(r.err))
		}
	}
	for _, p := range c.phases {
		name := "stop in " + p.ID
		stopped(name, c.run(ctx, name, c.request(nil), func(line string) bool { return strings.HasPrefix(line, `{"at":"`+p.ID+`"`) }, 0o755))
	}
	stopped("input closed", c.run(ctx, "input closed", c.request(nil), func(string) bool { return true }, 0o755))

	// A request it cannot use is refused with "bad-request", before anything is made.
	refused := func(name string, r ran, field string) {
		var s *worker.Stopped
		switch {
		case !errors.As(r.err, &s) || s.Code != "bad-request":
			c.found(name, "it was to stop with \"bad-request\": %s", why(r.err))
		case field != "" && s.Facts["field"] != field:
			c.found(name, "its \"bad-request\" names the field %q, not %q", s.Facts["field"], field)
		}
		if left, _ := os.ReadDir(r.out); len(left) != 0 {
			c.found(name, "it refused the request and left %d files", len(left))
		}
	}
	refused("wrong request: not JSON", c.run(ctx, "wrong request: not JSON", worker.Raw("this is no request"), nil, 0o755), "")
	refused("wrong request: no folder", c.run(ctx, "wrong request: no folder", worker.Raw("{}"), nil, 0o755), "out")
	const unknown = "a-field-no-worker-knows"
	refused("wrong request: unknown field", c.run(ctx, "wrong request: unknown field", c.request(map[string]any{unknown: 1}), nil, 0o755), unknown)

	// A folder it cannot write to is said as that. Root can write anywhere, so the case is left out for root.
	if os.Geteuid() != 0 {
		r := c.run(ctx, "cannot write", c.request(nil), nil, 0o555)
		var s *worker.Stopped
		if !errors.As(r.err, &s) || s.Code != "cannot-write" && s.Code != "no-space" {
			c.found("cannot write", "it was to stop with \"cannot-write\": %s", why(r.err))
		}
	}
	return c.findings
}
