package assemble

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTheRunnerStartsOnlyWhatItKnows(t *testing.T) {
	ctx := context.Background()
	if _, err := (System{}).Run(ctx, Call{Argv: []string{"python3", "-c", "1"}}); err == nil || !strings.Contains(err.Error(), "is not a program hao runs") {
		t.Fatalf("a name from PATH: %v", err)
	}
	// a program of the kit: by its whole path, and only with the environment the assembler made for it
	if _, err := (System{}).Run(ctx, Call{Argv: []string{"/bin/echo", "x"}}); err == nil {
		t.Fatal("a program by its path, without an environment, was started")
	}
	out, err := System{}.Run(ctx, Call{Argv: []string{"/usr/bin/env"}, Env: map[string]string{"ONLY": "this"}, Capture: true})
	if err != nil || string(out) != "ONLY=this\n" {
		t.Fatalf("a kit program's environment: %q %v", out, err)
	}
	// one of macOS's tools: a fixed environment, whatever this program has
	t.Setenv("HAO_TARGET_MODEL", "from outside")
	var said bytes.Buffer
	_, err = System{}.Run(ctx, Call{Argv: []string{"sh", "-c", "echo $PATH $LC_ALL [$HAO_TARGET_MODEL]; exit 7"}, Out: &said})
	if exitCode(err) != 7 || said.String() != "/usr/bin:/bin:/usr/sbin:/sbin C []\n" {
		t.Fatalf("a tool: %q %v", said.String(), err)
	}
	// arch is used by refreshAOT to test x86_64/Rosetta availability
	if out, err := (System{}).Run(ctx, Call{Argv: []string{"arch"}, Capture: true}); err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("arch rejected or failed: %q %v", out, err)
	}
	// overlayTool maps known Apple full paths (like /usr/bin/ditto) to places names, and leaves unknown paths alone
	var got []string
	tool := overlayTool(func(_ context.Context, argv ...string) error { got = argv; return nil })
	_ = tool(ctx, "/usr/bin/ditto", "--hfsCompression", "a", "b")
	if strings.Join(got, " ") != "ditto --hfsCompression a b" {
		t.Fatalf("overlayTool ditto: %v", got)
	}
	_ = tool(ctx, "/tmp/not-a-place", "a")
	if strings.Join(got, " ") != "/tmp/not-a-place a" {
		t.Fatalf("overlayTool unknown: %v", got)
	}
}

// A stop ends the running command and everything it started.
func TestAStopEndsTheCommandsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	go func() {
		// the script ignores the interrupt, and so does what it started
		_, err := System{Grace: 300 * time.Millisecond}.Run(ctx, Call{Argv: []string{"sh", "-c", "trap '' INT; sleep 600 & echo $! > " + pidFile + "; wait"}})
		done <- err
	}()
	var pid int
	for range 200 {
		if data, err := os.ReadFile(pidFile); err == nil && len(data) > 1 {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the command did not start")
	}
	stopped := errors.New("stopped by the test")
	began := time.Now()
	cancel(stopped)
	var err error
	select {
	case err = <-done:
	case <-time.After(Grace + 10*time.Second):
		t.Fatal("the runner did not return")
	}
	if !errors.Is(err, stopped) {
		t.Fatalf("got %v", err)
	}
	for range 100 {
		if syscall.Kill(pid, 0) != nil {
			if took := time.Since(began); took > 5*time.Second {
				t.Fatalf("it took %v", took)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("what the command started is still running")
}
