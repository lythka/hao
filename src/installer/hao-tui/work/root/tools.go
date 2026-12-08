package root

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// macOS's tools, where macOS keeps them: no PATH decides what runs as root.
var places = map[string]string{
	"df":       "/bin/df",
	"diskutil": "/usr/sbin/diskutil",
	"hdiutil":  "/usr/bin/hdiutil",
	"mount":    "/sbin/mount",
	"tar":      "/usr/bin/tar",
	"umount":   "/sbin/umount",
}

const (
	usualLimit   = 2 * time.Minute
	cleanupLimit = 10 * time.Second // for one command that puts things back: it is not cancelled, so it must end
	killAfter    = 2 * time.Second
)

// call is one command.
type call struct {
	argv  []string
	prog  string        // the program itself, when it is not one of macOS's: the Python this helper checked
	limit time.Duration // 0: usualLimit
	grace time.Duration // how long it may go on by itself after a cancel
	out   io.Writer     // gets its output as it comes, besides the result
}

// runner runs a command and returns its standard output. A test puts another one here.
type runner func(context.Context, call) ([]byte, error)

// Run implements engine.Host, so the disk rules ask with the same commands.
func (r runner) Run(ctx context.Context, argv ...string) ([]byte, error) {
	return r(ctx, call{argv: argv})
}

// clean gives FN a context for putting things back: it goes on when CTX has ended, and ends by itself.
func (r runner) clean(ctx context.Context, argv ...string) ([]byte, error) {
	return r(context.WithoutCancel(ctx), call{argv: argv, limit: cleanupLimit})
}

// system runs commands on this Mac. Each has a process group of its own, so a cancel ends everything it started. Output and
// errors are kept apart: hdiutil warns on standard error in the middle of its property list.
func system(log func(string)) runner {
	return func(ctx context.Context, c call) ([]byte, error) {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		prog := c.prog
		if prog == "" {
			if prog = places[c.argv[0]]; prog == "" {
				return nil, fmt.Errorf("%s is not a program hao runs", c.argv[0])
			}
		}
		var out, errs bytes.Buffer
		cmd := &exec.Cmd{Path: prog, Args: c.argv, Dir: "/", Env: []string{"PATH=" + systemPath, "LC_ALL=C"}, Stdout: &out, Stderr: &errs,
			SysProcAttr: &syscall.SysProcAttr{Setpgid: true}, WaitDelay: killAfter}
		if c.out != nil {
			cmd.Stdout = io.MultiWriter(&out, c.out)
		}
		if c.prog == "" && changes(c.argv) {
			log("$ " + strings.Join(c.argv, " "))
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		ended := make(chan error, 1)
		go func() { ended <- cmd.Wait() }()
		err := wait(ctx, cmd.Process.Pid, ended, c)
		if errors.Is(err, exec.ErrWaitDelay) { // it ended well; something it started still holds its output
			err = nil
		}
		if err != nil {
			return out.Bytes(), &engine.CommandError{Argv: c.argv, Stderr: strings.TrimSpace(errs.String()), Err: err}
		}
		return out.Bytes(), nil
	}
}

// wait returns how the command ended, and ends it when CTX does or when it takes too long.
func wait(ctx context.Context, pid int, ended <-chan error, c call) error {
	limit := c.limit
	if limit == 0 {
		limit = usualLimit
	}
	late := time.NewTimer(limit)
	defer late.Stop()
	var why error
	select {
	case err := <-ended:
		return err
	case <-late.C:
		why = fmt.Errorf("it took longer than %v", limit)
	case <-ctx.Done():
		why = context.Cause(ctx)
		if c.grace > 0 {
			select {
			case err := <-ended:
				return err
			case <-time.After(c.grace):
			}
		}
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-ended:
		_ = syscall.Kill(-pid, syscall.SIGKILL) // what it started may have ignored the first one
	case <-time.After(killAfter):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-ended
	}
	return why
}

// changes reports a command that changes something: only those are worth a line in the log.
func changes(argv []string) bool {
	if len(argv) < 2 {
		return true
	}
	switch argv[0] + " " + argv[1] {
	case "diskutil info", "diskutil list", "hdiutil info", "df -P":
		return false
	case "diskutil apfs":
		return len(argv) < 3 || argv[2] != "list"
	}
	return true
}
