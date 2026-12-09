package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// built is the folder of the test workers, made when the first test needs it: the fuzz tests never do.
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
	if path := os.Getenv("HAO_WORKER_TEST_APP"); path != "" {
		app(path, os.Getenv("HAO_WORKER_TEST_OUT"))
	}
	code := m.Run()
	if built.dir != "" {
		os.RemoveAll(built.dir)
	}
	os.Exit(code)
}

// The app's words for the test worker.
var testPhases = []Phase{
	{ID: "list", Doing: "listing", Unit: "files"},
	{ID: "write", Doing: "writing", Unit: "bytes"},
	{ID: "check", Doing: "checking", Unit: "files"},
	{ID: "finish", Doing: "finishing"},
}

func testWorker(t *testing.T, arch string) Worker {
	path := filepath.Join(programs(t), arch, "hao-test-worker")
	return Worker{Path: path, SHA256: workertest.SHA256(path), Phases: testPhases, Trace: &Trace{}}
}

// try runs W with REQUEST in a new folder and returns the result, the step as it was, the folder and the error.
func try(t *testing.T, ctx context.Context, w Worker, request any) (*Result, *workertest.Ran, string, error) {
	t.Helper()
	out := t.TempDir()
	var res *Result
	ran, err := workertest.Step(ctx, func(ctx context.Context, rep *work.Report) (err error) {
		res, err = w.Run(ctx, rep, request, out)
		return err
	})
	return res, ran, out, err
}

func TestAWorkerRunsAndItsProgressIsTheSteps(t *testing.T) {
	for _, arch := range workertest.Archs() {
		t.Run(arch, func(t *testing.T) {
			w := testWorker(t, arch)
			res, ran, out, err := try(t, context.Background(), w, map[string]any{"files": 5, "size": 200000, "seed": 9, "threads": 3})
			if err != nil {
				t.Fatalf("%v\n%s", err, strings.Join(ran.Log, "\n"))
			}
			if len(res.Files) != 6 || res.Counts["files"] != 5 || res.Counts["bytes"] != 1000000 {
				t.Errorf("result %+v", res)
			}
			for _, f := range res.Files {
				if info, err := os.Stat(filepath.Join(out, f.Path)); err != nil || info.Size() != f.Size {
					t.Errorf("%s: %v", f.Path, err)
				}
			}
			if v := ran.Board.Step("s"); v.State != work.Done || v.Fraction != 1 {
				t.Errorf("the step ended %s at %v", v.State, v.Fraction)
			}
			// What a person would have read: each phase in the app's words with its unit, a fraction that never goes back
			// and is whole only at the end, and at the end the app's own check of every byte.
			var phases []string
			last := 0.0
			for _, e := range ran.Events {
				p, ok := e.(work.Progress)
				if !ok {
					continue
				}
				if name := p.Phase + "/" + p.Unit; len(phases) == 0 || phases[len(phases)-1] != name {
					phases = append(phases, name)
				}
				if p.Fraction < last || p.Fraction >= 1 {
					t.Fatalf("fraction %v after %v", p.Fraction, last)
				}
				last = p.Fraction
			}
			if got, want := strings.Join(phases, " "), "listing/files writing/ checking/files finishing/ reading back/"; got != want {
				t.Errorf("phases %q, want %q", got, want)
			}
			if last < 0.999 {
				t.Errorf("the last fraction before the end is %v", last)
			}
			log := strings.Join(ran.Log, "\n")
			for _, want := range []string{"test-worker, build 1", "5 files of 200000 bytes from seed 9", "test-worker: standard output goes to the log"} {
				if !strings.Contains(log, want) {
					t.Errorf("the log has no %q:\n%s", want, log)
				}
			}
			if tr := w.Trace; tr.Killed || tr.Exit != 0 || !strings.HasPrefix(tr.Lines[0], `{"hao":1,`) || !strings.HasPrefix(tr.Lines[1], `{"plan":[`) ||
				!strings.HasPrefix(tr.Lines[len(tr.Lines)-1], `{"result":`) {
				t.Errorf("trace %+v", tr)
			}
		})
	}
}

func TestItsStopsAreSaidInTheAppsWords(t *testing.T) {
	w := testWorker(t, workertest.Archs()[0])
	w.Stops = map[string]func(map[string]string) *work.Stop{"input-differs": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "a library is not the one this release was made for", Why: f["file"], Left: "nothing was made"}
	}}
	request := map[string]any{"files": 1, "size": 1, "differs": "libobjc.A.dylib\x1b[31m"}
	_, _, _, err := try(t, context.Background(), w, request)
	var stop *work.Stop
	var said *Stopped
	if !errors.As(err, &stop) || stop.What != "a library is not the one this release was made for" || stop.Why != "libobjc.A.dylib[31m" ||
		!errors.As(err, &said) || said.Code != "input-differs" {
		t.Errorf("%#v", err)
	}
	// A code this app has no words for is said plainly, and what the worker said goes to the log.
	w.Stops = nil
	_, ran, _, err := try(t, context.Background(), w, request)
	if !errors.As(err, &stop) || stop.What != "a part of hao stopped" || !strings.Contains(stop.Why, "input-differs") || len(stop.Do) == 0 {
		t.Errorf("%#v", err)
	}
	if log := strings.Join(ran.Log, "\n"); !strings.Contains(log, "input-differs: file=libobjc.A.dylib[31m") {
		t.Errorf("log:\n%s", log)
	}
	// The stops every worker shares have words here.
	_, _, _, err = try(t, context.Background(), w, map[string]any{"files": 1, "size": 1, "colour": "red"})
	if !errors.As(err, &stop) || stop.What != "a part of hao was asked for something it does not understand" || stop.Why != "colour: unknown" {
		t.Errorf("%#v", err)
	}
}

func TestAProgramThatIsNotTheReleasesIsNotStarted(t *testing.T) {
	w := testWorker(t, workertest.Archs()[0])
	w.SHA256 = strings.Repeat("0", 64)
	_, _, out, err := try(t, context.Background(), w, map[string]any{"files": 1, "size": 1})
	var stop *work.Stop
	if !errors.As(err, &stop) || stop.What != "a part of hao is not the one this release was made with" || stop.Left != "it was not used" {
		t.Fatalf("%#v", err)
	}
	if left, _ := os.ReadDir(out); len(left) != 0 || len(w.Trace.Lines) != 0 {
		t.Errorf("it ran: %v %v", left, w.Trace.Lines)
	}
	w = testWorker(t, workertest.Archs()[0])
	w.Path = filepath.Join(t.TempDir(), "missing")
	if _, _, _, err := try(t, context.Background(), w, map[string]any{}); !errors.As(err, &stop) {
		t.Errorf("%#v", err)
	}
}

func TestAFileThatIsNotTheSameAnyMore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "program")
	if err := os.WriteFile(path, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := func() os.FileInfo {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	first := stat()
	if !same(first, stat()) {
		t.Error("an untouched file is not the same")
	}
	// renamed away and back: the same bytes in the same file, and still it was not there for a moment
	os.Rename(path, path+"2")
	os.Rename(path+"2", path)
	if same(first, stat()) {
		t.Error("a file that was moved away and back counts as untouched")
	}
	first = stat()
	os.WriteFile(path+"2", []byte("two"), 0o755)
	os.Rename(path+"2", path)
	if same(first, stat()) {
		t.Error("another file in its place counts as the same")
	}
	first = stat()
	f, _ := os.OpenFile(path, os.O_WRONLY, 0)
	f.WriteAt([]byte("t"), 0)
	f.Close()
	os.Chtimes(path, first.ModTime(), first.ModTime())
	if same(first, stat()) {
		t.Error("a file written in place, with its old time put back, counts as the same")
	}
}

func TestStoppingClosesItsInputAndItCleansUp(t *testing.T) {
	for _, phase := range []string{"list", "write", "check", "finish"} {
		t.Run(phase, func(t *testing.T) {
			w := testWorker(t, workertest.Archs()[0])
			ctx, cancel := context.WithCancelCause(context.Background())
			cause := errors.New("the person stopped it")
			w.Trace.Each = func(line string) {
				if strings.HasPrefix(line, `{"at":"`+phase+`"`) {
					cancel(cause)
				}
			}
			_, ran, out, err := try(t, ctx, w, map[string]any{"files": 3, "size": 1000, "wait": phase})
			if !errors.Is(err, cause) {
				t.Fatalf("%v", err)
			}
			if tr := w.Trace; tr.Killed || tr.Exit != 1 || tr.Lines[len(tr.Lines)-1] != `{"stop":{"code":"stopped","facts":{}}}` {
				t.Errorf("trace %+v", tr)
			}
			if left, _ := os.ReadDir(out); len(left) != 0 {
				t.Errorf("it left %v", left)
			}
			if v := ran.Board.Step("s"); v.State != work.Stopped {
				t.Errorf("the step ended %s", v.State)
			}
		})
	}
}

func TestAResultTheReleaseDoesNotExpect(t *testing.T) {
	w := testWorker(t, workertest.Archs()[0])
	request := map[string]any{"files": 1, "size": 10, "seed": 1}
	res, _, _, err := try(t, context.Background(), w, request)
	if err != nil {
		t.Fatal(err)
	}
	w.Want = map[string]string{}
	for _, f := range res.Files {
		w.Want[f.Path] = f.SHA256
	}
	if _, _, _, err := try(t, context.Background(), w, request); err != nil {
		t.Fatalf("the same result is refused: %v", err)
	}
	var stop *work.Stop
	_, _, _, err = try(t, context.Background(), w, map[string]any{"files": 1, "size": 10, "seed": 2})
	if !errors.As(err, &stop) || stop.What != "what was made is not what this release expects" || stop.Why != "the file made/file-0000.bin differs" {
		t.Errorf("another seed: %#v", err)
	}
	w.Want["made/more.bin"] = strings.Repeat("a", 64)
	_, _, _, err = try(t, context.Background(), w, request)
	if !errors.As(err, &stop) || stop.Why != "the file made/more.bin differs" {
		t.Errorf("a file that is missing: %#v", err)
	}
}

func TestARequestIsOneObjectWithTheFolder(t *testing.T) {
	line, err := requestLine(struct {
		Files int    `json:"files"`
		Name  string `json:"name"`
	}{3, "a\nb"}, "/tmp/out")
	if err != nil || string(line) != `{"files":3,"name":"a\nb","out":"/tmp/out"}`+"\n" {
		t.Errorf("%s %v", line, err)
	}
	for _, bad := range []any{[]int{1}, "text", nil, map[string]any{"out": "/x"}, func() {}} {
		if _, err := requestLine(bad, "/tmp/out"); err == nil {
			t.Errorf("%v is taken for a request", bad)
		}
	}
	if _, err := requestLine(map[string]any{}, "relative"); err == nil {
		t.Error("a relative folder is taken")
	}
}

func TestAnAppWithoutTheWordsStopsTheWorker(t *testing.T) {
	w := testWorker(t, workertest.Archs()[0])
	w.Phases = testPhases[:3]
	_, _, _, err := try(t, context.Background(), w, map[string]any{"files": 1, "size": 1})
	var f *Fault
	if !errors.As(err, &f) || f.Rule != "words" || !strings.Contains(f.Detail, `"finish"`) {
		t.Errorf("%v", err)
	}
	w = testWorker(t, workertest.Archs()[0])
	w.Phases = append([]Phase{{ID: "list", Doing: "listing", Unit: "bytes"}}, testPhases[1:]...)
	_, _, _, err = try(t, context.Background(), w, map[string]any{"files": 1, "size": 1})
	if !errors.As(err, &f) || f.Rule != "words" || !strings.Contains(f.Detail, `counts "files"`) {
		t.Errorf("%v", err)
	}
}

// A worker that is silent is ended when its time for the hello is over: /bin/sleep is no worker.
func TestWhatIsNoWorkerIsEnded(t *testing.T) {
	w := Worker{Path: "/bin/sleep", SHA256: workertest.SHA256("/bin/sleep"), Args: []string{"600"}, Grace: 100 * time.Millisecond, Trace: &Trace{}}
	_, _, _, err := try(t, context.Background(), w, map[string]any{})
	var f *Fault
	if !errors.As(err, &f) || f.Rule != "silent" || !w.Trace.Killed {
		t.Errorf("%v %+v", err, w.Trace)
	}
}

// app is this test program standing in for the hao app: it runs the test worker, says on standard output when the
// worker waits in its second phase, and never stops it. The test kills it.
func app(path, out string) {
	w := Worker{Path: path, SHA256: workertest.SHA256(path), Phases: testPhases, Trace: &Trace{}}
	w.Trace.Each = func(line string) {
		if strings.HasPrefix(line, `{"at":"write"`) {
			fmt.Println(w.Trace.PID)
		}
	}
	_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error {
		_, err := w.Run(ctx, rep, map[string]any{"files": 2, "size": 10, "wait": "write"}, out)
		return err
	})
	fmt.Println("ended:", err)
	os.Exit(3)
}

// When the app is killed nobody is left to stop the worker. Its input closes with the app, and it cleans up and ends.
func TestTheAppIsKilledAndTheWorkerEnds(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), "HAO_WORKER_TEST_APP="+filepath.Join(programs(t), workertest.Archs()[0], "hao-test-worker"), "HAO_WORKER_TEST_OUT="+out)
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Fscan(stdout, &pid); err != nil || pid <= 0 {
		t.Fatalf("the app did not get its worker to the second phase: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "made")); err != nil {
		t.Fatalf("the worker has made nothing yet: %v", err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	for range 500 { // far less than the worker's ten seconds: it only has a folder to remove
		if syscall.Kill(pid, 0) != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("the worker is still there after its app was killed")
	}
	if left, _ := os.ReadDir(out); len(left) != 0 {
		t.Errorf("it left %v", left)
	}
}
