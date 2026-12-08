// Package worker runs one of hao's heavy programs (a worker) as a step. A worker is a separate program of ours, in C,
// C++ or Objective-C, that does one job: it gets one request, says how far it is in messages this package checks
// strictly, and leaves files this package reads back. The contract is src/worker/README.md; the worker's side of it is
// the C library beside that file.
//
// A worker says ids, numbers and names. The words a person reads are here in the app: a Phase for each phase of its
// plan, a work.Stop for each of its stop codes.
package worker

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Grace is how long a worker has from its input closing to its end, and from its last message to its end. Then it is
// killed with everything it started.
const Grace = 10 * time.Second

// maxAtASecond is how many counts of one phase may come in a second before the worker is taken for broken. The library
// sends ten.
const maxAtASecond = 50

// Phase is the app's words for one phase of a worker's plan.
type Phase struct {
	ID    string // the worker's id for it: "layout"
	Doing string // what a person reads while it runs: "arranging libraries"
	Unit  string // what it counts, as the worker's plan must say too: "libraries", "bytes"; empty: nothing
}

// Worker is one of hao's heavy programs and what this app knows about it.
type Worker struct {
	// Path is the program and SHA256 its checksum, which is checked before it starts.
	Path, SHA256 string
	// Args are for a worker that is still a script: Path is then its interpreter. A worker of ours takes none.
	Args []string
	// Phases are the phases this app has words for. A phase of the plan that is not here, or counts something else, is
	// a fault of the release, and the worker is stopped.
	Phases []Phase
	// Stops gives the words for the worker's own stop codes, and may give other words for the ones every worker shares.
	Stops map[string]func(facts map[string]string) *work.Stop
	// Want is what the release knows of the result: path to sha256. A result without one of them, or with another
	// checksum for it, is refused.
	Want map[string]string
	// CheckShare is the share of the step's time that reading the result back takes, 0 to 1; 0 is 0.02.
	CheckShare float64
	// Grace is used in place of the package's Grace when it is not 0: for tests.
	Grace time.Duration
	// Trace, when it is not nil, is filled with what the run was.
	Trace *Trace

	now func() time.Time
}

// Trace is one run as it was: for the conformance test, and for a record of a run.
type Trace struct {
	PID    int               // the worker's process, from its start
	Each   func(line string) // called with every message as it comes, before it is checked
	Lines  []string          // every message, in order, up to the first that broke the contract
	Exit   int               // the exit status; -1 when a signal ended it
	Killed bool              // it had to be killed
	Fault  *Fault            // how it broke the contract, also when the run was stopped and Run returned that
}

// Raw is a request that is sent as it is, with no folder added: for the conformance test, which sends wrong ones.
type Raw []byte

// Run runs the worker with REQUEST, which becomes one JSON object with the folder OUT added as "out". OUT exists, and
// the worker writes nowhere else. Its progress becomes REP's, by its plan's weights. Run returns when the worker and
// everything it started are gone. When CTX ends the worker's input is closed; it has Grace to clean up.
//
// The result's files were read back and are what the result says. Every failure is a *work.Stop in the app's words;
// its cause is a *Stopped (the worker's own stop), a *Fault (it broke the contract) or the error of the system.
func (w Worker) Run(ctx context.Context, rep *work.Report, request any, out string) (*Result, error) {
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	if w.now == nil {
		w.now = time.Now
	}
	line, err := requestLine(request, out)
	if err != nil {
		return nil, err
	}
	held, before, err := w.checked()
	if err != nil {
		return nil, w.stop(rep, "not-this-release", map[string]string{"file": filepath.Base(w.Path)}, err)
	}
	defer held.Close()

	r := &run{w: w, rep: rep, grace: cmp.Or(w.Grace, Grace)}
	if err := r.start(line, out); err != nil {
		return nil, w.stop(rep, "cannot-start", nil, err)
	}
	if w.Trace != nil {
		w.Trace.PID = r.pid
	}
	// macOS cannot start a program from an open file, so the path was resolved once more when it started. The file there
	// must still be the one that was read, untouched: then what runs is what was checked.
	now, err1 := os.Stat(w.Path)
	again, err2 := held.Stat()
	if err := errors.Join(err1, err2); err != nil || !same(before, now) || !same(before, again) {
		r.kill()
		r.follow(ctx) // nothing was asked of it yet: the request is written only below
		return nil, w.stop(rep, "not-this-release", map[string]string{"file": filepath.Base(w.Path)},
			cmp.Or(err, errors.New("the program changed while it was started")))
	}
	go func() { _, _ = r.in.Write(line) }() // a worker that does not read must not hold the app
	r.follow(ctx)

	if t := w.Trace; t != nil {
		t.Lines, t.Exit, t.Killed, t.Fault = r.lines, r.exit, r.killed, r.broke
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if r.broke != nil {
		return nil, w.stop(rep, "broke-the-contract", nil, r.broke)
	}
	switch end := r.c.End.(type) {
	case *Stopped:
		switch {
		case r.exit == 0:
			return nil, w.stop(rep, "broke-the-contract", nil, fault("end", "a stop, and the exit status of a result"))
		case end.Code == "stopped":
			return nil, w.stop(rep, "broke-the-contract", nil, fault("end", "it says it was stopped, and nobody stopped it"))
		}
		return nil, w.stop(rep, end.Code, end.Facts, end)
	case *Result:
		if r.exit != 0 {
			return nil, w.stop(rep, "broke-the-contract", nil, fault("end", "a result, and the exit status %d", r.exit))
		}
		return w.readBack(ctx, rep, end, out)
	}
	how := fmt.Sprintf("exit status %d", r.exit)
	if r.exit < 0 {
		how = "a signal ended it"
	}
	return nil, w.stop(rep, "broke-the-contract", nil, fault("end", "it ended without a result or a stop: %s; its last line: %s", how, r.lastLine()))
}

// requestLine is REQUEST as the one line a worker reads.
func requestLine(request any, out string) ([]byte, error) {
	if raw, ok := request.(Raw); ok {
		return append(slices.Clone([]byte(raw)), '\n'), nil
	}
	if !filepath.IsAbs(out) {
		return nil, fmt.Errorf("a fault in hao: the worker's folder %q is not an absolute path", out)
	}
	text, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("a fault in hao: the worker's request: %w", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(text, &obj); err != nil || obj == nil {
		return nil, errors.New("a fault in hao: the worker's request is not an object")
	}
	if _, has := obj["out"]; has {
		return nil, errors.New(`a fault in hao: the worker's request names "out" itself`)
	}
	obj["out"], _ = json.Marshal(out)
	text, err = json.Marshal(obj)
	return append(text, '\n'), err
}

// checked opens the program and reads all of it: the file that is returned open has the checksum the release names.
func (w Worker) checked() (*os.File, os.FileInfo, error) {
	if !filepath.IsAbs(w.Path) || !shaForm.MatchString(w.SHA256) {
		return nil, nil, errors.New("a fault in hao: a worker needs an absolute path and its sha256")
	}
	f, err := os.Open(w.Path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a file")
	}
	h := sha256.New()
	if err == nil {
		_, err = io.Copy(h, f)
	}
	if got := hex.EncodeToString(h.Sum(nil)); err == nil && got != w.SHA256 {
		err = fmt.Errorf("%s has the sha256 %s, the release names %s", w.Path, got, w.SHA256)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// same reports that A and B are one file that was not written, replaced or renamed in between: a change of any kind
// moves the time of the last change, which only root can set back.
func same(a, b os.FileInfo) bool {
	sa, oka := a.Sys().(*syscall.Stat_t)
	sb, okb := b.Sys().(*syscall.Stat_t)
	return oka && okb && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && sa.Ctimespec == sb.Ctimespec
}

// run is one worker that was started.
type run struct {
	w     Worker
	rep   *work.Report
	grace time.Duration
	cmd   *exec.Cmd
	pid   int
	in    *os.File // its standard input: open as long as it may work
	msgs  *os.File // what it writes on descriptor 3
	log   *os.File // its standard output and error

	c      Checker
	broke  *Fault
	lines  []string
	exit   int
	killed bool
	item   string
	atFrom time.Time // the second in which the counts of a phase are counted
	atN    int

	mu   sync.Mutex
	last string // the last line of its own output
}

func (r *run) start(line []byte, out string) error {
	files := make([]*os.File, 0, 6)
	pipe := func() (*os.File, *os.File, error) {
		rd, wr, err := os.Pipe()
		if err == nil {
			files = append(files, rd, wr)
		}
		return rd, wr, err
	}
	inR, inW, err1 := pipe()
	logR, logW, err2 := pipe()
	msgR, msgW, err3 := pipe()
	if err := errors.Join(err1, err2, err3); err != nil {
		for _, f := range files {
			f.Close()
		}
		return err
	}
	r.cmd = exec.Command(r.w.Path, r.w.Args...)
	r.cmd.Dir = out
	// Nothing of the app's environment: a request is the only way to ask a worker for something.
	r.cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR=" + out}
	// A session of its own: it cannot read or change the terminal the app draws on, and everything it starts is in its
	// group, so ending the group ends them.
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	r.cmd.Stdin, r.cmd.Stdout, r.cmd.Stderr = inR, logW, logW
	r.cmd.ExtraFiles = []*os.File{msgW} // descriptor 3
	err := r.cmd.Start()
	inR.Close()
	logW.Close()
	msgW.Close()
	if err != nil {
		inW.Close()
		logR.Close()
		msgR.Close()
		return err
	}
	r.pid, r.in, r.msgs, r.log = r.cmd.Process.Pid, inW, msgR, logR
	return nil
}

func (r *run) kill() {
	r.killed = true
	_ = syscall.Kill(-r.pid, syscall.SIGKILL)
}

// started reports whether something of the worker's group is still there once the worker itself is gone.
func (r *run) started() bool {
	for range 25 {
		if err := syscall.Kill(-r.pid, 0); errors.Is(err, syscall.ESRCH) {
			return false
		}
		time.Sleep(20 * time.Millisecond) // a program that has ended and is not buried yet
	}
	return true
}

type heard struct {
	line []byte
	err  error
}

// follow reads what the worker says until it and everything it started are gone.
func (r *run) follow(ctx context.Context) {
	msgs := make(chan heard)
	go func() {
		br := bufio.NewReaderSize(r.msgs, 64<<10)
		for {
			line, err := readLine(br, MaxLine)
			if err == nil || len(line) > 0 && errors.Is(err, io.EOF) {
				msgs <- heard{line: line}
			}
			if err != nil {
				msgs <- heard{err: err}
				return
			}
		}
	}()
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		br := bufio.NewReaderSize(r.log, 64<<10)
		for {
			line, err := readLine(br, 16<<10)
			if text := strings.TrimRight(clean(string(line)), " "); text != "" {
				r.rep.Log(work.Info, text)
				r.mu.Lock()
				r.last = text
				r.mu.Unlock()
			}
			if err != nil && !errors.Is(err, errTooLong) {
				return
			}
		}
	}()
	exited := make(chan error, 1)
	go func() { exited <- r.cmd.Wait() }()

	// One clock at a time: for the hello, for the end after the input closed, for the end after the last message, and
	// for what holds the worker's output open after it.
	timer, why := time.NewTimer(3*r.grace), "hello"
	defer timer.Stop()
	arm := func(d time.Duration, reason string) {
		timer.Reset(d)
		why = reason
	}
	breaks := func(f *Fault) {
		if r.broke == nil {
			r.broke = f
		}
		r.kill()
	}
	stopping, gone, heardAll, left := false, false, false, false
	done := ctx.Done()
	for !gone || !heardAll {
		select {
		case h := <-msgs:
			switch {
			case h.err != nil:
				heardAll = true
				if errors.Is(h.err, errTooLong) {
					breaks(fault("message", "a line of more than %d bytes", MaxLine))
				}
			case r.broke == nil:
				if t := r.w.Trace; t != nil {
					r.lines = append(r.lines, string(h.line))
					if t.Each != nil {
						t.Each(string(h.line))
					}
				}
				had := r.c.End != nil
				if f := r.take(h.line); f != nil {
					breaks(f)
				} else if why == "hello" {
					timer.Stop()
					why = ""
				}
				if r.c.End != nil && !had && !stopping && !gone {
					arm(r.grace, "leave")
				}
			}
		case err := <-exited:
			gone = true
			r.exit = r.cmd.ProcessState.ExitCode()
			_ = err
			if r.started() {
				r.kill()
				left = true // said once its last messages are read: what they break comes first
			}
			arm(2*time.Second, "held")
		case <-done:
			done, stopping = nil, true
			r.in.Close()
			if !gone {
				arm(r.grace, "stop")
			}
		case <-timer.C:
			switch why {
			case "hello":
				breaks(fault("silent", "no hello in %v", 3*r.grace))
			case "leave":
				breaks(fault("end", "it was still there %v after its last message", r.grace))
			case "stop":
				r.kill()
			case "held": // something left the group and holds descriptor 3: closing our end ends the reading
				r.msgs.Close()
				if !stopping && r.broke == nil {
					r.broke = fault("left-running", "something it started holds its messages open after it ended")
				}
			}
			why = ""
		}
	}
	if left && !stopping && r.broke == nil {
		r.broke = fault("left-running", "something it started was still running when it ended")
	}
	r.in.Close()
	r.msgs.Close()
	select {
	case <-logged:
	case <-time.After(2 * time.Second):
		r.log.Close()
		<-logged
		if !stopping && r.broke == nil {
			r.broke = fault("left-running", "something it started holds its output open after it ended")
		}
	}
	r.log.Close()
	_ = syscall.Kill(-r.pid, syscall.SIGKILL) // nothing of the step may stay behind
}

var errTooLong = errors.New("line too long")

// readLine reads one line of at most MAX bytes. A longer one is read to its end and returned cut, with errTooLong.
func readLine(br *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, err := br.ReadSlice('\n')
		if len(line)+len(part) <= max+1 {
			line = append(line, part...)
		} else {
			long = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		line = []byte(strings.TrimRight(string(line), "\r\n"))
		if long && err == nil {
			err = errTooLong
		}
		return line, err
	}
}

func (r *run) lastLine() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cmp.Or(r.last, "none")
}

// take checks one message and gives the step what it says.
func (r *run) take(line []byte) *Fault {
	m, err := Parse(line)
	if err != nil {
		return fault("message", "%v: %s", err, short(line))
	}
	before := r.c.Phase
	if err := r.c.Next(m); err != nil {
		var f *Fault
		errors.As(err, &f)
		return f
	}
	switch m := m.(type) {
	case *Hello:
		r.rep.Log(work.Info, fmt.Sprintf("%s, build %s", m.Worker, clean(m.Build)))
	case Plan:
		shares := make([]float64, 0, len(m)+1)
		sum := 0.0
		for _, p := range m {
			i := slices.IndexFunc(r.w.Phases, func(ph Phase) bool { return ph.ID == p.ID })
			if i < 0 {
				return fault("words", "this app has no words for the phase %q", p.ID)
			}
			if r.w.Phases[i].Unit != p.Unit {
				return fault("words", "the phase %q counts %q, this app expects %q", p.ID, p.Unit, r.w.Phases[i].Unit)
			}
			shares = append(shares, p.Weight)
			sum += p.Weight
		}
		share := cmp.Or(min(max(r.w.CheckShare, 0), 0.9), 0.02)
		r.rep.Weigh(append(shares, sum*share/(1-share))...) // the last phase is the app's own: reading the result back
	case *At:
		c := &r.c
		if c.Phase != before {
			p := c.Plan[c.Phase]
			i := slices.IndexFunc(r.w.Phases, func(ph Phase) bool { return ph.ID == p.ID })
			if r.item != "" {
				r.item = ""
				r.rep.Item("")
			}
			r.rep.PhaseOf(r.w.Phases[i].Doing, unitWord(p.Unit), max(c.Total, 0))
			r.atN, r.atFrom = 0, r.w.now()
		}
		if now := r.w.now(); now.Sub(r.atFrom) >= time.Second {
			r.atN, r.atFrom = 0, now
		}
		if r.atN++; r.atN > maxAtASecond {
			return fault("flood", "more than %d counts of the phase %s in a second", maxAtASecond, m.Phase)
		}
		if c.Plan[c.Phase].Unit != "" && (c.Done > 0 || c.Total > 0) {
			r.rep.Set(c.Done, max(c.Total, 0))
		}
		if c.Item != r.item {
			r.item = c.Item
			r.rep.Item(c.Item)
		}
	case *Log:
		r.rep.Log(m.Level, clean(m.Text))
	}
	return nil
}

// unitWord is a plan's unit as work.Progress has it: bytes are the unit that needs no word.
func unitWord(unit string) string {
	if unit == "bytes" {
		return ""
	}
	return unit
}

func short(line []byte) string {
	const most = 200
	s := clean(string(line))
	if len(s) > most {
		s = strings.ToValidUTF8(s[:most], "") + "…"
	}
	return s
}

// readBack reads every file of the result: the app trusts nothing a worker says about what it made.
func (w Worker) readBack(ctx context.Context, rep *work.Report, res *Result, out string) (*Result, error) {
	var total int64
	for _, f := range res.Files {
		total += f.Size
	}
	rep.Item("")
	rep.PhaseOf("reading back", "", total)
	root, err := os.OpenRoot(out)
	if err != nil {
		return nil, w.stop(rep, "broke-the-contract", nil, fault("files", "its folder cannot be opened: %v", err))
	}
	defer root.Close()
	named := map[string]bool{}
	for _, f := range res.Files {
		named[f.Path] = true
		rep.Item(f.Path)
		got, n, err := hashIn(ctx, root, f.Path, rep)
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		switch {
		case err != nil:
			return nil, w.stop(rep, "broke-the-contract", nil, fault("files", "the result's file %s cannot be read: %v", f.Path, err))
		case n != f.Size || got != f.SHA256:
			return nil, w.stop(rep, "broke-the-contract", nil,
				fault("files", "the result's file %s is %d bytes with the sha256 %s; the worker said %d and %s", f.Path, n, got, f.Size, f.SHA256))
		}
		if want, pinned := w.Want[f.Path]; pinned && want != got {
			return nil, w.stop(rep, "result-differs", map[string]string{"file": f.Path, "sha256": got, "expected": want}, nil)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(w.Want)) {
		if !named[path] {
			return nil, w.stop(rep, "result-differs", map[string]string{"file": path, "sha256": "", "expected": w.Want[path]}, nil)
		}
	}
	return res, nil
}

// hashIn reads the plain file PATH below ROOT, counting its bytes, and returns its sha256 and size. A link is not a
// file a worker made.
func hashIn(ctx context.Context, root *os.Root, path string, rep *work.Report) (string, int64, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, errors.New("not a plain file")
	}
	f, err := root.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, rep.Reader(&alive{ctx: ctx, r: f}))
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// alive is a reader that ends when its context does.
type alive struct {
	ctx context.Context
	r   io.Reader
}

func (a *alive) Read(b []byte) (int, error) {
	if err := context.Cause(a.ctx); err != nil {
		return 0, err
	}
	return a.r.Read(b)
}
