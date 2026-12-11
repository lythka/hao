package root

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/work"
)

// The test binary is also every other process: run as "sudo" it is a false sudo, as "app" a false app, with the argument
// __root the helper. A false sudo reads how to behave from the files beside it.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == rootCommand {
		if os.Geteuid() != 0 && os.Getenv("HAO_TEST") != "" {
			os.Exit(testHelper(os.Getenv("HAO_TEST")))
		}
		code, _ := handle(onlyTheTestImage) // the owner's test with the real sudo, or the refusal
		os.Exit(code)
	}
	switch dir := filepath.Dir(os.Args[0]); filepath.Base(os.Args[0]) {
	case "sudo":
		fakeSudo(dir)
	case "app":
		fakeApp(dir)
	}
	os.Exit(m.Run())
}

const password = "correct horse battery"

// fakeSudo behaves like sudo -S: the prompt on standard error, the password read byte by byte, three tries.
func fakeSudo(dir string) {
	say := func(s string) { fmt.Fprint(os.Stderr, s) }
	mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
	env, _ := json.Marshal([][]string{os.Args, os.Environ()})
	f, _ := os.OpenFile(filepath.Join(dir, "ran"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(f, string(env))
	f.Close()
	i := slices.Index(os.Args, "-p")
	prompt, command := os.Args[i+1], os.Args[slices.Index(os.Args, "--")+1:]
	line := func() (string, bool) {
		var b []byte
		c := make([]byte, 1)
		for {
			if n, _ := os.Stdin.Read(c); n != 1 {
				return string(b), false
			}
			if c[0] == '\n' {
				return string(b), true
			}
			b = append(b, c[0])
		}
	}
	switch string(mode) {
	case "allowed": // NOPASSWD, or Touch ID
	case "nobody":
		say("sudo: a password is required\n")
		os.Exit(1)
	case "broken": // asks and dies, every time
		say(prompt + "\nsudo: PAM authentication error: System error\n")
		os.Exit(1)
	case "slow": // the first one gives up, as after passwd_timeout
		if _, err := os.Stat(filepath.Join(dir, "gave-up")); err != nil {
			say(prompt)
			_ = os.WriteFile(filepath.Join(dir, "gave-up"), nil, 0o600)
			say("\nsudo: timed out reading password\nsudo: a password is required\n")
			os.Exit(1)
		}
		fallthrough
	default:
		for try := 1; ; try++ {
			say(prompt)
			got, ok := line()
			if !ok {
				say("\nsudo: no password was provided\nsudo: a password is required\n")
				os.Exit(1)
			}
			if got == password {
				break
			}
			if try == 3 {
				say("sudo: 3 incorrect password attempts\n")
				os.Exit(1)
			}
			say("Sorry, try again.\n")
		}
		if string(mode) == "guest" {
			say("guest is not in the sudoers file.\nThis incident has been reported to the administrator.\n")
			os.Exit(1)
		}
	}
	err := syscall.Exec(command[0], command, []string{"HAO_TEST=" + dir, "SUDO_UID=501"})
	say(err.Error())
	os.Exit(1)
}

// testHelper is the helper without root. It works on images this user attached, and keeps its folder in DIR.
func testHelper(dir string) int {
	defer os.WriteFile(filepath.Join(dir, "helper-ended"), nil, 0o600)
	return serve(func(h *helper) {
		h.drives = &drives{run: h.run, owner: os.Getuid(), hold: openDisk, enter: openVolume, pause: sleep,
			refuse: func(ctx context.Context, q *eraseRequest) string {
				return notThisImage(ctx, h.run, q, filepath.Join(dir, "usb.img"))
			}}
		h.recovery = newRecovery(h.run, nil, nil)
		h.recovery.tmp = filepath.Join(dir, "tmp")
		if exists(filepath.Join(dir, "hang")) {
			h.recovery.apply = func(ctx context.Context, _ string, _ []string) error {
				cmd := exec.Command("/bin/sh", "-c", `trap '' TERM; echo $$ > "$1/child.new"; mv "$1/child.new" "$1/child"; exec sleep 600`, "child", dir)
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if err := cmd.Start(); err != nil {
					return err
				}
				<-ctx.Done()
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				_ = cmd.Wait()
				return context.Cause(ctx)
			}
		}
	})
}

// stage is a folder with a false sudo in it.
func stage(t *testing.T, mode string) (dir string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	self, err := os.Executable()
	must(t, err)
	must(t, os.Symlink(self, filepath.Join(dir, "sudo")))
	must(t, os.Mkdir(filepath.Join(dir, "tmp"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0o600))
	return dir
}

// person answers the job's questions and keeps everything the job said.
type person struct {
	mu      sync.Mutex
	answers []string // "" closes the question
	before  func(n int)
	asked   []*work.Ask
	said    []string
	let     int // how often the password was accepted
	wait    chan struct{}
}

// testJob is a minimal in-package job runner implementing diskio.Session for root helper tests,
// keeping internal/disk/priv free of internal/plan/jobs imports.
type testJob struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	events chan []work.Event
	done   chan struct{}
	err    error
}

type testRun struct {
	ctx   context.Context
	mu    sync.Mutex
	queue []work.Event
	undos []func(context.Context) error
}

func beginTestJob(parent context.Context, fn func(*testRun) error) *testJob {
	ctx, cancel := context.WithCancelCause(parent)
	j := &testJob{
		ctx:    ctx,
		cancel: cancel,
		events: make(chan []work.Event, 64),
		done:   make(chan struct{}),
	}
	r := &testRun{ctx: ctx}
	stopFlush := make(chan struct{})
	flushed := make(chan struct{})
	flush := func() {
		r.mu.Lock()
		q := r.queue
		r.queue = nil
		r.mu.Unlock()
		if len(q) > 0 {
			j.events <- q
		}
	}
	go func() {
		defer close(flushed)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				flush()
			case <-stopFlush:
				flush()
				return
			}
		}
	}()
	go func() {
		defer close(j.done)
		j.err = fn(r)
		r.runUndos()
		close(stopFlush)
		<-flushed
		close(j.events)
	}()
	return j
}

func (j *testJob) Events() <-chan []work.Event { return j.events }
func (j *testJob) Done() <-chan struct{}       { return j.done }
func (j *testJob) Stop()                       { j.cancel(work.ErrStopped) }
func (j *testJob) Wait() error                 { <-j.done; return j.err }

func (r *testRun) Put(e work.Event) {
	r.mu.Lock()
	r.queue = append(r.queue, e)
	r.mu.Unlock()
}
func (r *testRun) Now() time.Time             { return time.Now() }
func (r *testRun) Context() context.Context   { return r.ctx }
func (r *testRun) UndoAt(_ int, what string, fn func(context.Context) error) {
	r.Undo(what, fn)
}
func (r *testRun) OpenSpan(time.Time) func(time.Time, int64) *work.Metrics {
	return func(time.Time, int64) *work.Metrics { return nil }
}

func (r *testRun) Log(level work.Level, text string) {
	r.Put(work.Line{Level: level, Text: text, At: time.Now()})
}

func (r *testRun) Undo(_ string, fn func(context.Context) error) {
	r.mu.Lock()
	r.undos = append(r.undos, fn)
	r.mu.Unlock()
}

func (r *testRun) runUndos() {
	r.mu.Lock()
	list := r.undos
	r.undos = nil
	r.mu.Unlock()
	for i := len(list) - 1; i >= 0; i-- {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		_ = list[i](ctx)
		cancel()
	}
}

func (r *testRun) Password(ctx context.Context, why, wrong string) ([]byte, error) {
	a := &work.Ask{Kind: work.AskPassword, Title: "Administrator password", Text: why, Wrong: wrong}
	b, _, err := work.AskWait(ctx, a, func(ask *work.Ask) { r.Put(ask) })
	return b, err
}

func (r *testRun) Accepted() {
	r.Put(work.Accepted{At: time.Now()})
}

func (r *testRun) Step(id work.StepID, fn func(context.Context, *work.Report) error) error {
	rep := work.NewReport(id, r)
	err := fn(r.ctx, rep)
	if err != nil {
		r.Put(work.End{Step: id, State: work.Failed, Err: err, At: time.Now()})
	} else {
		r.Put(work.End{Step: id, State: work.Done, At: time.Now()})
	}
	return err
}

func (p *person) follow(j *testJob) {
	p.wait = make(chan struct{})
	go func() {
		defer close(p.wait)
		for batch := range j.Events() {
			for _, e := range batch {
				p.mu.Lock()
				if a, ok := e.(*work.Ask); ok {
					n := len(p.asked)
					p.asked = append(p.asked, a)
					if p.before != nil {
						p.before(n)
					}
					switch {
					case n >= len(p.answers):
					case p.answers[n] == "":
						a.Cancel()
					default:
						a.Answer([]byte(p.answers[n]))
					}
				} else {
					if _, ok := e.(work.Accepted); ok {
						p.let++
					}
					p.said = append(p.said, fmt.Sprintf("%+v", e))
					if l, ok := e.(work.End); ok && l.Err != nil {
						p.said = append(p.said, everything(l.Err))
					}
				}
				p.mu.Unlock()
			}
		}
	}()
}

func everything(err error) string {
	s := err.Error()
	var stop *work.Stop
	if errors.As(err, &stop) {
		s += fmt.Sprintf(" %+v", *stop)
		if stop.Err != nil {
			s += " " + stop.Err.Error()
		}
	}
	return s
}

const step = work.StepID("step")

// job runs FN as the only step of a job, with the person's ANSWERS, and returns how it ended and what was said.
func job(t *testing.T, p *person, fn func(*testRun, context.Context, *work.Report) error) error {
	t.Helper()
	j := beginTestJob(t.Context(), func(r *testRun) error {
		return r.Step(step, func(ctx context.Context, rep *work.Report) error { return fn(r, ctx, rep) })
	})
	p.follow(j)
	p.end(t)
	return j.Wait()
}

func (p *person) end(t *testing.T) {
	t.Helper()
	select {
	case <-p.wait:
	case <-time.After(3 * time.Minute):
		t.Fatal("the job does not end")
	}
}

func (p *person) log() string { return strings.Join(p.said, "\n") }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(everything(err))
	}
}

func stopped(t *testing.T, err error) *work.Stop {
	t.Helper()
	var s *work.Stop
	if !errors.As(err, &s) {
		t.Fatalf("not a Stop: %v", err)
	}
	return s
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not in a minute: " + what)
		}
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }
