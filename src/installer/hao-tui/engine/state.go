package engine

import (
	"strings"
)

// State is a verdict or a step's progress, in one vocabulary for every screen: a check, a hao event, a step of the
// build, a toast. Its mark is style.Styles.Mark.
type State uint8

const (
	Waiting State = iota // not started, or plain news
	Active               // running now
	OK
	Warn // reported, not stopping
	Fail
	Skip
	Info
)

// ParseState reads the words hao and the app use: ok, pass, done; warn, warning; fail, failed, error; skip; info;
// active. Anything else is Waiting.
func ParseState(s string) State {
	switch strings.ToLower(s) {
	case "ok", "pass", "done":
		return OK
	case "warn", "warning":
		return Warn
	case "fail", "failed", "error":
		return Fail
	case "skip":
		return Skip
	case "info":
		return Info
	case "active":
		return Active
	}
	return Waiting
}

func (s State) String() string {
	return [...]string{"waiting", "active", "ok", "warn", "fail", "skip", "info"}[s]
}

// Outcome is how a run ended, whoever ran it: the Go installer, or hao's own run.end. One card draws it
// (style.Styles.Card), in the app and in the terminal after the app exits.
type Outcome struct {
	OK        bool
	Title     string // what happened, or what stopped it
	Facts     []Row  // label and value rows: Release, Drive, Time, Next
	Why       string
	Cause     string
	Untouched string // what was left as it was
	Options   []string
	Code      int // the exit code
}

// OutcomeOf is hao's run.end event as an outcome.
func OutcomeOf(e Ev) Outcome {
	o := Outcome{OK: e.State() == OK, Title: e.Str("text"), Why: e.Str("why"), Cause: e.Str("cause"),
		Options: e.List("options")}
	if !o.OK || o.Title == "" {
		o.Title = e.Str("what")
	}
	if !o.OK {
		o.Code = 1
	}
	return o
}

// Outcome is a safe stop as an outcome.
func (s *Stop) Outcome() Outcome {
	return Outcome{Title: "Stopped: " + s.What, Untouched: s.Untouched, Options: s.Options, Code: 1}
}
