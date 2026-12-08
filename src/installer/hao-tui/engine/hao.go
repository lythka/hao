package engine

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Ev is one event from `hao COMMAND --log json`: {"ev": NAME, "t": SECONDS, "text": ..., "ok"|"state": ...}. Every
// hao command speaks it, so the app runs the real hao (the Python CLI) for anything it has not ported, and parity
// is free.
type Ev map[string]any

// Name is the event's kind: "doctor.check", "release.check", "run.end" ...
func (e Ev) Name() string { return e.Str("ev") }

// Str is a field as text ("" when absent or null).
func (e Ev) Str(k string) string {
	switch v := e[k].(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprint(int64(v))
		}
		return fmt.Sprint(v)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// List is a field that holds a list of strings (run.end's options).
func (e Ev) List(k string) []string {
	var out []string
	if l, ok := e[k].([]any); ok {
		for _, v := range l {
			out = append(out, fmt.Sprint(v))
		}
	}
	return out
}

// State is the event's verdict: OK, Warn, Fail, Skip, or Waiting for plain news. hao says it as "state" (PASS, ok,
// warn, SKIP ...) or as "ok" (true, false, null).
func (e Ev) State() State {
	if st := ParseState(e.Str("state")); st != Waiting && st != Active && st != Info {
		return st
	}
	switch v := e["ok"].(type) {
	case bool:
		switch {
		case v:
			return OK
		case e.Name() == "run.end" || strings.HasSuffix(e.Name(), "failed") || strings.HasSuffix(e.Name(), "error"):
			return Fail
		}
		return Warn // hao's notes (unsigned, not checked) say ok: false without stopping anything
	}
	return Waiting
}

// Int is a number field (0 when absent).
func (e Ev) Int(k string) int64 {
	if v, ok := e[k].(float64); ok {
		return int64(v)
	}
	if v, ok := e[k].(int64); ok {
		return v
	}
	if v, ok := e[k].(int); ok {
		return int64(v)
	}
	return 0
}

// NewEv is an event in hao's shape, for runners that make their own: NewEv("step.start", "step", NAME, "index", 1).
func NewEv(name string, kv ...any) Ev {
	e := Ev{"ev": name}
	for i := 0; i+1 < len(kv); i += 2 {
		e[fmt.Sprint(kv[i])] = kv[i+1]
	}
	return e
}

// Line is what a row shows: the event's own text, or its detail, or its name and fields.
func (e Ev) Line() string {
	if e.Name() == "download.plan" {
		n, _ := e["bytes"].(float64)
		return fmt.Sprintf("%s files, %s to download into %s", e.Str("files"), HumanSize(int64(n)), Tilde(e.Str("cache")))
	}
	for _, k := range []string{"text", "detail", "what", "message"} {
		if s := e.Str(k); s != "" {
			return strings.Join(strings.Fields(s), " ")
		}
	}
	var parts []string
	for k := range e {
		if k != "ev" && k != "t" {
			parts = append(parts, k+"="+e.Str(k))
		}
	}
	return e.Name() + " " + strings.Join(parts, " ")
}

// Hao is how to run the Python hao: a release's own (its kit and its Python), a checkout's tools/hao/hao under
// python3.14 -I, or `hao` on the PATH.
type Hao struct {
	Argv []string // the program and the arguments before the command
	Demo bool     // play recorded events instead of running anything
}

// FindHao looks in the hao tree first (a release's kit or a checkout), then the PATH. In the demo, commands that only read (explain)
// still run the real hao when there is one; the rest play recordings.
func FindHao(top string, demo bool) (Hao, bool) {
	h, ok := findHao(top)
	h.Demo = demo
	return h, ok || demo
}

func findHao(top string) (Hao, bool) {
	if top != "" {
		p := filepath.Join(top, "tools", "hao", "hao")
		if _, err := os.Stat(p); err == nil {
			// a release: pipeline/bootstrap.sh unpacks hao-VERSION/kit and hao-VERSION/runtime, and hao runs on that
			// Python only, so a user's Mac needs no other
			if py := filepath.Join(top, "..", "runtime", "python", "bin", "python3.12"); isFile(py) {
				return Hao{Argv: []string{filepath.Clean(py), "-I", "-B", p}}, true
			}
			if py, err := exec.LookPath("python3.14"); err == nil {
				return Hao{Argv: []string{py, "-I", p}}, true
			}
		}
	}
	if p, err := exec.LookPath("hao"); err == nil {
		return Hao{Argv: []string{p}}, true
	}
	return Hao{}, false
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// Command is the exec.Cmd for `hao ARGS...` as a person would type it (for tea.ExecProcess: hao asks for the
// password itself and owns the terminal).
func (h Hao) Command(args ...string) *exec.Cmd {
	return exec.Command(h.Argv[0], append(append([]string(nil), h.Argv[1:]...), args...)...)
}

// Line is the command as text, for the screen and the clipboard, the home folder as ~.
func (h Hao) Line(args ...string) string {
	out := []string{"hao"}
	for _, a := range args {
		out = append(out, Tilde(a))
	}
	return strings.Join(out, " ")
}

// Tilde writes a path under the home folder as ~/...
func Tilde(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

// Stream runs `hao ARGS... --log json` and sends each event, then closes the channel. A line that is not JSON
// arrives as {"ev": "text"}; the end is always a run.end (hao's own, or one made from the exit status).
func (h Hao) Stream(ctx context.Context, args ...string) <-chan Ev {
	ch, in := h.StreamIn(ctx, args...)
	_ = in.Close() // nothing to answer: hao reads end of input and takes its defaults or stops
	return ch
}

// StreamIn is Stream with hao's standard input kept open: write a line to answer what hao asks (a question, a typed
// confirmation, the NetBoot server's yes or no). Close it when the run needs no more answers.
func (h Hao) StreamIn(ctx context.Context, args ...string) (<-chan Ev, io.WriteCloser) {
	textOnly := len(args) > 0 && args[0] == "explain" // explain prints text, not events
	if h.Demo && (!textOnly || len(h.Argv) == 0) {
		ch := make(chan Ev, 64)
		go playDemo(ctx, ch, args)
		return ch, nopCloser{}
	}
	if !textOnly {
		args = append(args, "--log", "json")
	}
	return StreamProgram(ctx, append(append([]string(nil), h.Argv...), args...))
}

// StreamProgram runs ARGV with the same contract as Stream: JSON lines are events, other lines are text events, and
// the last event is a run.end (the program's own, or one made from its exit status). Its standard input stays open
// for answers until the returned writer is closed.
func StreamProgram(ctx context.Context, argv []string) (<-chan Ev, io.WriteCloser) {
	ch := make(chan Ev, 64)
	if len(argv) == 0 {
		ch <- Ev{"ev": "run.end", "ok": false, "what": "nothing to run"}
		close(ch)
		return ch, nopCloser{}
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// HAO_THEME: hao would otherwise ask the terminal for its background (OSC 11 on /dev/tty), which belongs to the
	// app; hao is dark only.
	// HAO_APP: hao never asks for the password itself here; the app did (admin.Authorization).
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "HAO_THEME=dark", "HAO_APP=1")
	// A stop is an interrupt to the program's own process group, as ctrl+c in a terminal would be: hao ends its
	// children (sudo relays it to the root ones: the assembler, the NetBoot server) and reports its run.end. Only
	// if it has not ended ten seconds later is it killed.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGCONT) // a child frozen on a terminal read takes the interrupt only when it runs again
		return err
	}
	cmd.WaitDelay = 10 * time.Second
	in, inErr := cmd.StdinPipe()
	out, outErr := cmd.StdoutPipe()
	if inErr != nil || outErr != nil {
		ch <- Ev{"ev": "run.end", "ok": false, "what": errors.Join(inErr, outErr).Error()}
		close(ch)
		return ch, nopCloser{}
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		ch <- Ev{"ev": "run.end", "ok": false, "what": filepath.Base(argv[0]) + " could not start", "cause": err.Error()}
		close(ch)
		return ch, nopCloser{}
	}
	go func() {
		defer close(ch)
		ended := false
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var e Ev
			if json.Unmarshal(sc.Bytes(), &e) != nil || e.Name() == "" {
				e = Ev{"ev": "text", "text": sc.Text()}
			}
			ended = ended || e.Name() == "run.end"
			if ctx.Err() == nil {
				ch <- e
				continue
			}
			select { // stopping: the reader may have gone; what it does not take is dropped
			case ch <- e:
			case <-time.After(2 * time.Second):
			}
		}
		err := cmd.Wait()
		if !ended {
			e := Ev{"ev": "run.end", "ok": err == nil, "text": filepath.Base(argv[0]) + " finished"}
			if ctx.Err() != nil {
				e["ok"], e["what"] = false, "stopped"
			}
			var x *exec.ExitError
			if errors.As(err, &x) {
				e["what"], e["code"] = fmt.Sprintf("%s stopped with exit code %d", filepath.Base(argv[0]), x.ExitCode()), float64(x.ExitCode())
			}
			ch <- e
		}
	}()
	return ch, in
}

type nopCloser struct{}

func (nopCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopCloser) Close() error                { return nil }

// playDemo sends the recorded events for a command (real hao output, recorded with the home folder shortened to ~ or Home), a little
// apart, as the demo's stand-in for hao; it ends with a run.end as hao does.
func playDemo(ctx context.Context, ch chan<- Ev, args []string) {
	defer close(ch)
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	var evs []Ev
	if b, err := demoFiles.ReadFile("demo/" + name + ".jsonl"); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var e Ev
			if json.Unmarshal([]byte(l), &e) == nil {
				evs = append(evs, e)
			}
		}
	}
	if len(evs) == 0 || evs[len(evs)-1].Name() != "run.end" {
		evs = append(evs, Ev{"ev": "run.end", "ok": true, "text": "demo: nothing ran"})
	}
	for _, e := range evs {
		select {
		case <-time.After(demoPace):
		case <-ctx.Done():
			return
		}
		ch <- e
	}
}

//go:embed demo/*.jsonl
var demoFiles embed.FS

// demoPace is the time between recorded events (tests set it to zero).
var demoPace = 60 * time.Millisecond

// SetDemoPace changes it.
func SetDemoPace(d time.Duration) { demoPace = d }
