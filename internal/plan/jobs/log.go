package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lythka/hao/internal/core/work"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// logLines is how many lines of a job's log are kept: hao report reads a log of at most 4 MB.
const logLines = 5000

// logLine is how much of a line is kept.
const logLine = 500

// LogFile keeps a job's events in the folder hao's commands log to, in their form, so hao report finds them
// (tools/hao/src/report.py, save_log). The file is written again when a step begins or ends: a Mac that loses power leaves a log too.
type LogFile struct {
	path string
	head map[string]any
	now  func() time.Time

	mu     sync.Mutex
	events []map[string]any
	lines  int
	began  time.Time
	closed bool
	wake   chan struct{}
	ended  chan struct{}
}

// NewLogFile is the log of COMMAND in DIR (made when it is not there, and nobody else's to read). HEAD is what the report says about
// the hao that ran.
func NewLogFile(dir, command string, argv []string, head map[string]any) (*LogFile, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := &LogFile{head: map[string]any{"command": command, "argv": argv, "hao": head}, now: time.Now, wake: make(chan struct{}, 1), ended: make(chan struct{})}
	stamp := l.now().Format("20060102-150405")
	for n := 0; ; n++ {
		name := fmt.Sprintf("%s-%s.json", command, stamp)
		if n > 0 {
			name = fmt.Sprintf("%s-%s-%d.json", command, stamp, n)
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) && n < 10 {
			continue
		}
		if err != nil {
			return nil, err
		}
		l.path = f.Name()
		_ = f.Close()
		break
	}
	go func() {
		defer close(l.ended)
		for range l.wake {
			_ = l.write()
		}
	}()
	return l, nil
}

// Path is the file.
func (l *LogFile) Path() string { return l.path }

// Event implements Keeper.
func (l *LogFile) Event(e work.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed { // something that outlived its step
		return
	}
	add := func(at time.Time, ev string, more map[string]any) {
		if l.began.IsZero() {
			l.began = at
		}
		more["ev"], more["t"] = ev, at.Sub(l.began).Round(time.Millisecond).Seconds()
		l.events = append(l.events, more)
	}
	switch e := e.(type) {
	case work.Began:
		add(e.At, "run.start", map[string]any{"title": e.Plan.Title, "steps": len(e.Plan.Steps)})
	case work.Start:
		add(e.At, "step.start", map[string]any{"step": e.Step})
	case work.Held:
		add(e.At, "step.held", tell(e.Err, map[string]any{"step": e.Step, "state": e.State.String()}))
	case work.End:
		m := tell(e.Err, map[string]any{"step": e.Step, "state": e.State.String(), "note": e.Note})
		if e.Metrics != nil {
			m["metrics"] = e.Metrics
		}
		add(e.At, "step.end", m)
	case work.Span:
		m := map[string]any{"step": e.Step, "substep": e.Substep, "state": e.State.String()}
		if !e.Start.IsZero() && !l.began.IsZero() {
			m["start_t"] = max(0.0, e.Start.Sub(l.began).Round(time.Millisecond).Seconds())
		}
		if e.Metrics != nil {
			m["metrics"] = e.Metrics
		}
		add(e.At, "span", m)
	case work.Line:
		if l.lines++; l.lines > logLines { // the oldest goes: what a run ended with says why
			if i := slices.IndexFunc(l.events, func(m map[string]any) bool { return m["ev"] == "line" }); i >= 0 {
				l.events = slices.Delete(l.events, i, i+1)
			}
		}
		add(e.At, "line", map[string]any{"step": e.Step, "text": e.Text[:min(len(e.Text), logLine)]})
	case work.Finished:
		add(e.At, "run.end", tell(e.Err, map[string]any{"ok": e.Err == nil}))
	default: // questions and their answers are in no log, and progress says nothing afterwards
		return
	}
	if _, line := e.(work.Line); !line {
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
}

// tell adds what ERR says, in the words a person read and with its cause.
func tell(err error, m map[string]any) map[string]any {
	if err == nil {
		return m
	}
	m["error"] = err.Error()
	var s *work.Stop
	if errors.As(err, &s) {
		m["what"], m["why"], m["untouched"], m["options"] = s.What, s.Why, s.Left, s.Do
		if s.Err != nil {
			m["cause"] = s.Err.Error()
		}
	}
	return m
}

func (l *LogFile) write() error {
	l.mu.Lock()
	doc := map[string]any{"events": l.events}
	for k, v := range l.head {
		doc[k] = v
	}
	b, err := json.MarshalIndent(doc, "", " ")
	l.mu.Unlock()
	if err != nil {
		return err
	}
	part := l.path + ".part"
	if err := os.WriteFile(part, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(part, l.path)
}

// Close implements Keeper: the last state is written.
func (l *LogFile) Close() error {
	l.mu.Lock()
	l.closed = true
	close(l.wake)
	l.mu.Unlock()
	<-l.ended
	return l.write()
}
