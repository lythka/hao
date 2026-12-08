package conformance

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

var (
	given        = flag.String("worker", "", "the worker to check: its path")
	givenRequest = flag.String("request", "", "a file with a request the worker can do, without \"out\"")
	givenArgs    = flag.String("worker-args", "", "arguments, for a worker that is still a script")
)

var built struct {
	once sync.Once
	dir  string
	err  error
}

func programs(t *testing.T) string {
	t.Helper()
	built.once.Do(func() { built.dir, built.err = workertest.Programs() })
	if built.err != nil {
		t.Fatalf("the test worker cannot be built (it needs python3.14 and Xcode's clang): %v", built.err)
	}
	return built.dir
}

func TestMain(m *testing.M) {
	flag.Parse()
	code := m.Run()
	if built.dir != "" {
		os.RemoveAll(built.dir)
	}
	os.Exit(code)
}

// TestGiven checks the worker named by -worker with the request in -request.
func TestGiven(t *testing.T) {
	if *given == "" {
		t.Skip("no -worker")
	}
	s := Subject{Path: *given, Args: strings.Fields(*givenArgs)}
	text, err := os.ReadFile(*givenRequest)
	if err == nil {
		err = json.Unmarshal(text, &s.Request)
	}
	if err != nil {
		t.Fatalf("-request: %v", err)
	}
	for _, f := range Check(context.Background(), s, t.TempDir()) {
		t.Error(f)
	}
}

// The test worker keeps the contract, built for either processor.
func TestTheTestWorkerConforms(t *testing.T) {
	for _, arch := range workertest.Archs() {
		t.Run(arch, func(t *testing.T) {
			// It waits in no phase, so a stop may find it done already; "wait" makes each stop find it in its phase.
			s := Subject{Path: filepath.Join(programs(t), arch, "hao-test-worker"), Request: map[string]any{"files": 6, "size": 50000, "seed": 4, "threads": 4}}
			for _, f := range Check(context.Background(), s, t.TempDir()) {
				t.Error(f)
			}
		})
	}
}

// Each way of breaking the contract is caught, and this is how: the case that finds it and what it says.
func TestEveryBrokenWorkerIsCaught(t *testing.T) {
	for how, want := range map[string]string{
		// it lies
		"lie-sha":     "run: it broke the contract (files): the result's file a.txt is 3 bytes with the sha256 ba7816",
		"lie-size":    "run: it broke the contract (files): the result's file a.txt is 3 bytes",
		"lie-missing": "run: it broke the contract (files): the result's file a.txt cannot be read",
		"lie-path":    "run: it broke the contract (message): result: \"../a.txt\" is not a plain path below the folder",
		"lie-link":    "run: it broke the contract (files): the result's file link.txt cannot be read: not a plain file",
		"file-twice":  "run: it broke the contract (message): result: \"a.txt\" is given twice",
		"short":       "run: it broke the contract (counts): the phase work ended at 1 of 2",
		"past-total":  "run: it broke the contract (counts): the phase work is at 3 of 2",
		"back":        "run: it broke the contract (counts): the phase work went back from 2 to 1",
		"total-twice": "run: it broke the contract (counts): the phase work gave its total twice",
		// it hangs
		"silent": "plan: no hello and plan came: it broke the contract (silent): no hello in",
		"hang":   "run: it gave no end in the time the test allows a run",
		"stay":   "run: it broke the contract (end): it was still there",
		// it floods
		"flood":     "run: it broke the contract (flood): more than 50 counts of the phase work in a second",
		"long-line": "run: it broke the contract (message): a line of more than 4194304 bytes",
		// it prints what is no message on descriptor 3
		"garbage":       "plan: no hello and plan came: it broke the contract (message): not JSON: this is not a message",
		"unknown-field": "run: it broke the contract (message): at: the field \"speed\" is not one of the contract's",
		"field-twice":   "run: it broke the contract (message): the field \"done\" is given twice",
		"capital":       "run: it broke the contract (message): not one of the contract's messages",
		"fraction":      "run: it broke the contract (message): at: \"done\" is not a whole number from 0 up",
		"not-utf8":      "run: it broke the contract (message): not UTF-8",
		"wrong-version": "plan: no hello and plan came: it broke the contract (order): the hello is of version 2",
		"no-plan":       "plan: no hello and plan came: it broke the contract (order): progress before the plan",
		"empty-plan":    "plan: no hello and plan came: it broke the contract (message): plan: not a list of 1 to 1024 phases",
		"bad-weight":    "plan: no hello and plan came: it broke the contract (message): plan: phase 1: the weight is not a number above 0",
		"plan-twice":    "run: it broke the contract (order): a second plan",
		"unknown-phase": "run: it broke the contract (order): the phase \"other\" is not the running one or the next of the plan",
		// it ends in a way that is no end
		"no-end":      "run: it broke the contract (end): it ended without a result or a stop: exit status 0",
		"crash":       "run: it broke the contract (end): it ended without a result or a stop: a signal ended it",
		"exit-code":   "run: it broke the contract (end): a result, and the exit status 3",
		"stop-exit-0": "run: it broke the contract (end): a stop, and the exit status of a result",
		"after-end":   "run: it broke the contract (end): a message after the end",
		// it leaves a child behind
		"child":      "run: it broke the contract (left-running): something it started was still running when it ended",
		"child-away": "run: it broke the contract (left-running): something it started holds its output open after it ended",
		// it writes outside its folder
		"outside": "run: it wrote beside its folder: the folder above holds [canary out outside.txt]",
		// and a worker that does nothing wrong but takes no request apart is caught by the wrong requests
		"": "wrong request: unknown field: it was to stop with \"bad-request\": it gave a result",
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			s := Subject{Path: filepath.Join(programs(t), workertest.Archs()[0], "hao-broken-worker"), Request: map[string]any{"break": how},
				Grace: 300 * time.Millisecond, Limit: 3 * time.Second}
			found := Check(context.Background(), s, t.TempDir())
			if len(found) == 0 {
				t.Fatal("nothing was found")
			}
			var all []string
			for _, f := range found {
				all = append(all, f.String())
				if strings.HasPrefix(f.String(), want) {
					return
				}
			}
			t.Errorf("found\n  %s\nwant one that begins\n  %s", strings.Join(all, "\n  "), want)
		})
	}
}
