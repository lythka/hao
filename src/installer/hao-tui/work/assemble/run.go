// Package assemble puts macOS 27 together from a staged kit, into an image file or onto a whole disk: the layers of
// pipeline/stages/golden-image.py in its order, with its refusals, its record and its rules for going on after a failure.
// Everything outside this program is started through one Runner, so a test records it and nothing in a test touches a
// disk.
package assemble

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Call is one command.
type Call struct {
	Argv []string
	// Env is the whole environment of a program or script of the kit. Nil for one of macOS's own tools, which gets a
	// fixed one.
	Env map[string]string
	// In is the program's standard input; nil is none.
	In []byte
	// Capture says the standard output is an answer (a property list, JSON) and is returned.
	Capture bool
	// Background says it runs until the context ends, and Run returns once it has started.
	Background bool
	// Out gets the output as it comes.
	Out io.Writer
	// Limit is how long it may take; 0 is as long as it needs.
	Limit time.Duration
}

// Runner starts everything outside this program.
type Runner interface {
	Run(ctx context.Context, c Call) ([]byte, error)
}

// Grace is how long a stopped program may take to clean up after itself before it is killed: a recipe detaches its
// images in this time.
const Grace = 30 * time.Second

// places are macOS's tools, where macOS keeps them: no PATH decides what runs as root.
var places = map[string]string{
	"arch":              "/usr/bin/arch",
	"bless":             "/usr/sbin/bless",
	"caffeinate":        "/usr/bin/caffeinate",
	"chflags":           "/usr/bin/chflags",
	"chmod":             "/bin/chmod",
	"chown":             "/usr/sbin/chown",
	"cp":                "/bin/cp",
	"codesign":          "/usr/bin/codesign",
	"plutil":            "/usr/bin/plutil",
	"df":                "/bin/df",
	"diskutil":          "/usr/sbin/diskutil",
	"ditto":             "/usr/bin/ditto",
	"hdiutil":           "/usr/bin/hdiutil",
	"ls":                "/bin/ls",
	"lsbom":             "/usr/bin/lsbom",
	"mkbom":             "/usr/bin/mkbom",
	"mount":             "/sbin/mount",
	"/sbin/mount_msdos": "/sbin/mount_msdos",
	"/sbin/reboot":      "/sbin/reboot",
	"rm":                "/bin/rm",
	"sh":                "/bin/sh",
	"sw_vers":           "/usr/bin/sw_vers",
	"sync":              "/bin/sync",
	"umount":            "/sbin/umount",
	// the two tools that format and seal a cryptex image
	"/System/Library/Filesystems/apfs.fs/Contents/Resources/newfs_apfs":           "/System/Library/Filesystems/apfs.fs/Contents/Resources/newfs_apfs",
	"/System/Library/Filesystems/apfs.fs/Contents/Resources/apfs_prepare_cryptex": "/System/Library/Filesystems/apfs.fs/Contents/Resources/apfs_prepare_cryptex",
}

const toolPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// System runs commands on this Mac. Each has a process group of its own: a stop interrupts everything it started, and
// kills what is still there after Grace.
type System struct {
	// Grace is how long a stopped program may go on; 0: Grace.
	Grace time.Duration
}

// Run implements Runner.
func (s System) Run(ctx context.Context, c Call) ([]byte, error) {
	grace := s.Grace
	if grace == 0 {
		grace = Grace
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	prog, ok := places[c.Argv[0]]
	if !ok {
		// a program of the kit: only by its whole path, and only with the environment the assembler made for it
		if prog = c.Argv[0]; !filepath.IsAbs(prog) || c.Env == nil {
			return nil, fmt.Errorf("%s is not a program hao runs", c.Argv[0])
		}
	}
	env := []string{"PATH=" + toolPath, "LC_ALL=C"}
	if c.Env != nil {
		env = env[:0]
		for k, v := range c.Env {
			env = append(env, k+"="+v)
		}
	}
	var out, errs bytes.Buffer
	cmd := &exec.Cmd{Path: prog, Args: c.Argv, Dir: "/", Env: env, SysProcAttr: &syscall.SysProcAttr{Setpgid: true}}
	if c.In != nil {
		cmd.Stdin = bytes.NewReader(c.In)
	}
	sink := c.Out
	if sink == nil {
		sink = io.Discard
	}
	var merged *tail
	if c.Capture {
		cmd.Stdout, cmd.Stderr = &out, io.MultiWriter(&errs, sink)
	} else {
		merged = &tail{w: sink}
		cmd.Stdout, cmd.Stderr = merged, merged
	}
	if err := cmd.Start(); err != nil {
		return nil, &engine.CommandError{Argv: c.Argv, Err: err}
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	if c.Background {
		go func() { _ = wait(ctx, cmd.Process.Pid, ended, 0, time.Second) }()
		return nil, nil
	}
	if err := wait(ctx, cmd.Process.Pid, ended, c.Limit, grace); err != nil {
		if merged != nil {
			errs.Write(merged.last)
		}
		return out.Bytes(), &engine.CommandError{Argv: c.Argv, Stderr: strings.TrimSpace(errs.String()), Err: err}
	}
	return out.Bytes(), nil
}

// tail passes everything on and keeps the end, which is what a failed program said last.
type tail struct {
	w    io.Writer
	last []byte
}

func (t *tail) Write(p []byte) (int, error) {
	const keep = 4 << 10
	if t.last = append(t.last, p...); len(t.last) > keep {
		t.last = t.last[len(t.last)-keep:]
	}
	_, _ = t.w.Write(p)
	return len(p), nil
}

// wait returns how the command ended. When CTX ends or it takes longer than LIMIT, its group is interrupted, and killed
// after GRACE.
func wait(ctx context.Context, pid int, ended <-chan error, limit, grace time.Duration) error {
	var late <-chan time.Time
	if limit > 0 {
		t := time.NewTimer(limit)
		defer t.Stop()
		late = t.C
	}
	var why error
	select {
	case err := <-ended:
		return err
	case <-late:
		why = fmt.Errorf("it took longer than %v", limit)
	case <-ctx.Done():
		why = context.Cause(ctx)
	}
	_ = syscall.Kill(-pid, syscall.SIGINT)
	select {
	case <-ended:
		_ = syscall.Kill(-pid, syscall.SIGKILL) // what it started may have ignored the first one
	case <-time.After(grace):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-ended
	}
	return why
}

// exitCode is the status a failed command ended with; 1 when it did not say.
func exitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) && coded.ExitCode() > 0 {
		return coded.ExitCode()
	}
	return 1
}

// commandRow is one command in build.json, as golden-image.py records it.
type commandRow struct {
	Command []string
	Log     string
	Started string
	Seconds float64 // how long it ran; 0 for one left running
	Code    *int
}

// commands starts every command of a run through the Runner, keeps the list for build.json and each one's output in
// WORK/command-NNN.log.
type commands struct {
	runner  Runner
	work    string // empty: no log files
	now     func() time.Time
	say     func(string) // a line of a program's output, for the log
	mu      sync.Mutex   // commands may run at the same time: their rows and log numbers are taken under it
	entries []*commandRow
}

func (c *commands) call(ctx context.Context, call Call) ([]byte, error) {
	var log io.WriteCloser
	c.mu.Lock()
	start := c.now()
	row := &commandRow{Command: call.Argv, Started: start.UTC().Format("2006-01-02T15:04:05.000000+00:00")}
	if c.work != "" {
		row.Log = filepath.Join(c.work, fmt.Sprintf("command-%03d.log", len(c.entries)))
		if f, err := openNew(row.Log); err == nil {
			log = f
		}
	}
	c.entries = append(c.entries, row)
	c.mu.Unlock()
	say := c.say
	if call.Capture { // an answer's warnings go to its log file, not to the person
		say = nil
	}
	lines := &lineWriter{say: say}
	if call.Out = io.Writer(lines); log != nil {
		call.Out = io.MultiWriter(log, lines)
	}
	out, err := c.runner.Run(ctx, call)
	lines.flush()
	if log != nil {
		if call.Capture {
			_, _ = log.Write(out)
		}
		_ = log.Close()
	}
	code := 0
	if err != nil {
		code = exitCode(err)
	}
	if !call.Background {
		c.mu.Lock()
		row.Code = &code
		row.Seconds = c.now().Sub(start).Seconds()
		c.mu.Unlock()
	}
	return out, err
}

func (c *commands) run(ctx context.Context, argv ...string) error {
	_, err := c.call(ctx, Call{Argv: argv})
	return err
}

func (c *commands) read(ctx context.Context, argv ...string) ([]byte, error) {
	return c.call(ctx, Call{Argv: argv, Capture: true})
}

func (c *commands) plist(ctx context.Context, argv ...string) (engine.Dict, error) {
	out, err := c.read(ctx, argv...)
	if err != nil {
		return nil, err
	}
	v, err := engine.DecodePlist(out)
	if err != nil {
		return nil, fmt.Errorf("%s: the answer is no property list", strings.Join(argv, " "))
	}
	return engine.AsDict(v), nil
}

// lineWriter gives whole lines to SAY.
type lineWriter struct {
	say  func(string)
	rest []byte
}

func (l *lineWriter) Write(p []byte) (int, error) {
	if l.say == nil {
		return len(p), nil
	}
	l.rest = append(l.rest, p...)
	for {
		i := bytes.IndexByte(l.rest, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.say(strings.TrimRight(string(l.rest[:i]), "\r"))
		l.rest = l.rest[i+1:]
	}
}

func (l *lineWriter) flush() {
	if l.say != nil && len(l.rest) > 0 {
		l.say(string(l.rest))
	}
	l.rest = nil
}
