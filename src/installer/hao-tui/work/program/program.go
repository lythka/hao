// Package program runs an outside program as a step: one of hao's Python tools, until its part is Go, or a macOS tool
// that takes a while. The program stays out of sight: it has no terminal, its lines go to the log, and what it says about
// its progress becomes the step's own.
package program

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Grace is how long a stopped program may take to clean up after itself before it is killed. hao's tools detach their
// images and end their own children in this time.
const Grace = 30 * time.Second

// Command is a program to run.
type Command struct {
	Argv  []string
	Dir   string
	Env   []string // added to this process's environment
	Grace time.Duration
	// Events says that every line is an event in itself, not only those after "@hao": hao's own command with --log json.
	Events bool
}

// wrong finds the line that says what went wrong, when a program fails without an event of its own.
var wrong = regexp.MustCompile(`(?i)\b(error|failed|refused|cannot|could not|mismatch|no space|not found|differs)\b`)

// Run runs C until it ends. A line "@hao {...}" is what one of hao's tools says about itself: "progress" counts bytes,
// "stop" is its failure in a person's words. Every other line goes to the log. When CTX ends, the program and everything
// it started are interrupted, and killed if they are still there after Grace.
func Run(ctx context.Context, p *work.Report, c Command) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.Dir = c.Dir
	cmd.Env = append(append(os.Environ(), "HAO_EVENTS=1", "HAO_APP=1", "PYTHONUNBUFFERED=1", "NO_COLOR=1"), c.Env...)
	// A session of its own: it cannot read or change the terminal the app draws on, and everything it starts is in its
	// group, so stopping it stops them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	grace := c.Grace
	if grace == 0 {
		grace = Grace
	}
	cmd.WaitDelay = grace
	out, in, err := os.Pipe()
	if err != nil {
		return err
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = in, in
	p.Log(work.Info, "$ "+strings.Join(c.Argv, " "))
	if err := cmd.Start(); err != nil {
		in.Close()
		return &work.Stop{What: "a part of hao could not start", Why: err.Error(), Err: err,
			Do: []string{"run the install command again: it puts hao's files back in place"}}
	}
	in.Close()
	done := make(chan said, 1)
	go func() { done <- listen(out, p, c.Events) }()
	err = cmd.Wait()
	// Children that outlive the program would keep the pipe open and go on working: nothing of the step may stay behind.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	var s said
	select {
	case s = <-done:
	case <-time.After(5 * time.Second): // something left the group and holds the pipe: closing our end ends the reading
		out.Close()
		s = <-done
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err == nil {
		return nil
	}
	if s.stop != nil {
		s.stop.Err = err
		return s.stop
	}
	return &Failed{Program: name(c.Argv), Line: s.wrong, Err: err}
}

// Failed is a program that ended with an error and no words of its own. The step that ran it says what that means.
type Failed struct {
	Program string
	Line    string // the last line that looks like the reason, or its last line
	Err     error
}

func (f *Failed) Error() string {
	if f.Line == "" {
		return fmt.Sprintf("%s: %v", f.Program, f.Err)
	}
	return fmt.Sprintf("%s: %s", f.Program, f.Line)
}

func (f *Failed) Unwrap() error { return f.Err }

// name is the program as the log names it: the script, when an interpreter runs one.
func name(argv []string) string {
	for _, a := range argv[min(1, len(argv)-1):] {
		if !strings.HasPrefix(a, "-") {
			return a[strings.LastIndexByte(a, '/')+1:]
		}
	}
	return argv[0][strings.LastIndexByte(argv[0], '/')+1:]
}

// said is what a program's output came to.
type said struct {
	stop  *work.Stop
	wrong string
}

const maxLine = 1 << 20 // a longer line is cut: no tool of ours says that much at once

func listen(r io.Reader, p *work.Report, events bool) said {
	var s said
	var last string
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(br)
		if text := strings.TrimRight(clean(line), " "); text != "" {
			js, ok := strings.CutPrefix(strings.TrimSpace(line), "@hao ")
			if (ok || events) && event(js, p, &s) {
				// what the tool says about itself is the step's progress, not a log line
			} else {
				p.Log(work.Info, text)
				last = text
				if wrong.MatchString(text) && !strings.HasPrefix(text, "+ ") {
					s.wrong = text
				}
			}
		}
		if err != nil {
			if s.wrong == "" {
				s.wrong = last
			}
			return s
		}
	}
}

func readLine(br *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		part, err := br.ReadSlice('\n')
		if b.Len() < maxLine {
			b.Write(part)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return strings.TrimRight(b.String(), "\r\n"), err
	}
}

// clean keeps what can be shown: a program's line must not move the app's cursor or change its colours.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case r < 0x20 || r >= 0x7f && r < 0xa0:
			return -1
		}
		return r
	}, s)
}

// heard is an "@hao" event.
type heard struct {
	Ev, Name, Unit, What, Why, Cause, Untouched string
	Text                                        string
	OK                                          *bool
	Done, Total                                 float64
	Options                                     []string
}

// event takes one "@hao" event and reports whether it was one.
func event(js string, p *work.Report, s *said) bool {
	var e heard
	if json.Unmarshal([]byte(js), &e) != nil || e.Ev == "" {
		return false
	}
	if stop := e.stop(); stop != nil {
		s.stop = stop
	} else if e.Ev == "progress" && e.Total > 0 && (e.Unit == "" || e.Unit == "bytes") {
		p.Set(int64(e.Done), int64(e.Total))
	} else if e.Text != "" {
		p.Log(work.Info, clean(e.Text))
	}
	return true // build.plan, build.step and build.row repeat what the app's own plan and steps say
}

// stop is the failure E tells, or nil.
func (e heard) stop() *work.Stop {
	if e.Ev != "stop" && e.Ev != "stopped" && (e.Ev != "run.end" || e.OK == nil || *e.OK) {
		return nil
	}
	why := e.Why
	if why == "" {
		why = e.Cause
	}
	return &work.Stop{What: clean(e.What), Why: clean(why), Left: clean(e.Untouched), Do: e.Options}
}

// Refused is the failure one of hao's tools told in OUT, its whole output, when it was asked a question and not run as a step;
// nil when there is none.
func Refused(out []byte) *work.Stop {
	for line := range strings.Lines(string(out)) {
		var e heard
		if js, ok := strings.CutPrefix(line, "@hao "); ok && json.Unmarshal([]byte(js), &e) == nil {
			if stop := e.stop(); stop != nil {
				return stop
			}
		}
	}
	return nil
}
