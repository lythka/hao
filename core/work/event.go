// Package work does hao's jobs on this Mac (making the USB installer, building an image, serving NetBoot) and reports
// its own progress as typed events. It has no screen code: the app, the plain output and the tests fold the same events
// into the same Board.
package work

import (
	"errors"
	"strings"
	"syscall"
	"time"
)

// ErrStopped is why a job ended when the person stopped it.
var ErrStopped = errors.New("stopped")

// Cleanup levels for UndoAt: lower levels unwind before higher ones, LIFO within each level.
const (
	UndoTemp    = 10 // temporary files and scratch folders
	UndoMount   = 20 // mounted volumes
	UndoDetach  = 30 // attached disk images
	UndoDefault = 30 // default level used by Undo (preserves pure LIFO among plain Undo calls)
	UndoWorkDir = 40 // top-level work directory and caffeinate
)

// Source is where a part of macOS comes from; the app gives each its colour.
type Source uint8

// The sources, in the app's order.
const (
	GoldenGate Source = iota // macOS 27
	Tahoe                    // macOS 26, for what 27 dropped on Intel
	OCLP                     // OpenCore Legacy Patcher and OpenCore
	Hao                      // hao's own fixes and hao-runtime
	Tools                    // tools, and the drive itself
)

func (s Source) String() string {
	return [...]string{"Golden Gate", "Tahoe", "OCLP", "hao", "tools"}[s]
}

// LayerID names a layer of the stack; StepID a step of the job.
type (
	LayerID string
	StepID  string
)

// Layer is one layer of the stack the app draws, bottom first.
type Layer struct {
	ID     LayerID
	Name   string
	Source Source
	About  string // what it is, in a sentence or two of fact
}

// Step is one piece of work with a start and an end. It belongs to a layer.
type Step struct {
	ID    StepID
	Layer LayerID
	Name  string // "Intel drivers, tools, Recovery"
	Doing string // what it does while it runs, one line
	About string // what it is and what it is for, in a sentence or two of fact
	File  string // a download's file name
	From  string // the server it comes from
	Size  int64  // its bytes, when they are known before it runs
	// Weight is how long the step takes compared with the others, in minutes on the reference Mac. It decides how much
	// of its layer a finished step fills and the estimate of the time left; it is never shown as progress.
	Weight float64
}

// Plan is a whole job: its layers, and its steps in the order they are likely to run.
type Plan struct {
	Title  string
	Layers []Layer
	Steps  []Step
}

// State is how far a step or a layer is.
type State uint8

// The states.
const (
	Waiting State = iota
	Running
	Paused // the person holds it; what it has is kept
	Done
	Kept    // done by an earlier run: checked and used as it is
	Failed  // it stopped with an error
	Stopped // the user stopped the job while it ran
)

// Ended reports a state that does not change any more.
func (s State) Ended() bool { return s >= Done }

// OK reports a finished step whose result is there.
func (s State) OK() bool { return s == Done || s == Kept }

func (s State) String() string {
	return [...]string{"waiting", "running", "paused", "done", "kept", "failed", "stopped"}[s]
}

// Event is something the job says. The types below are all there are.
type Event interface{ event() }

// Began is the first event: the plan.
type Began struct {
	Plan Plan
	At   time.Time
}

// Start is a step's beginning. Run.Step sends it; nothing else does.
type Start struct {
	Step StepID
	At   time.Time
}

// Progress is how far the running step is. Only the newest one of a step is delivered.
type Progress struct {
	Step        StepID
	Phase       string // "downloading", "checking"; empty when the step has one phase
	Item        string // the file or part it is on
	Done, Total int64  // how much of this phase; Total 0: not known, and then the phase adds nothing to the fraction
	Unit        string // what Done and Total count: "libraries", "shaders", "files"; empty: bytes
	Fraction    float64
	At          time.Time
}

// Metrics records measured resource usage for a completed step or sub-step, including its child processes.
type Metrics struct {
	WallSec      float64 `json:"wall_s"`
	CPUUserSec   float64 `json:"cpu_user_s"`
	CPUSysSec    float64 `json:"cpu_sys_s"`
	DiskRead     uint64  `json:"disk_read_bytes"`
	DiskWrite    uint64  `json:"disk_write_bytes"`
	LogicalWrite uint64  `json:"logical_write_bytes"`
	ReportBytes  int64   `json:"report_bytes,omitempty"`
	PeakMem      uint64  `json:"peak_mem_bytes"`
	PeakThreads  int     `json:"peak_threads"`
	Subprocesses int     `json:"subprocesses,omitempty"`
}

// End is a step's end: Done, Kept, Failed or Stopped. Run.Step sends it, always.
type End struct {
	Step    StepID
	State   State
	Note    string // what it made: "19 files, each checked"
	Err     error
	At      time.Time
	Metrics *Metrics
}

// Span records a completed sub-step inside a step (such as a kit phase or an assembler layer/recipe).
type Span struct {
	Step    StepID
	Substep string
	State   State
	Start   time.Time
	At      time.Time
	Metrics *Metrics
}

// Held is a step of a Queue that does not run now and has not ended: Paused by the person, Waiting for a place again, or
// Failed and kept for another try. The next Start goes on with it.
type Held struct {
	Step  StepID
	State State
	Err   error // why it failed
	At    time.Time
}

// Level is how much a log line matters.
type Level uint8

// The levels.
const (
	Info Level = iota
	Warn
	Error
)

// Line is one line of the log.
type Line struct {
	Step  StepID // empty: the job itself
	Level Level
	Text  string
	At    time.Time
}

// Accepted says that the password given last was right: its question can close.
type Accepted struct{ At time.Time }

// Finished is the last event: the work has ended and cleaned up after itself. Err is nil when every step is there.
type Finished struct {
	Err error
	At  time.Time
}

func (Began) event()    {}
func (Start) event()    {}
func (Progress) event() {}
func (End) event()      {}
func (Span) event()     {}
func (Held) event()     {}
func (Line) event()     {}
func (Accepted) event() {}
func (Finished) event() {}
func (*Ask) event()     {}

// Stop is a failure in a person's words. Why and Left may be empty.
type Stop struct {
	What string   // what failed: "the USB drive could not be erased"
	Why  string   // why, when it is known and useful
	Left string   // the state things are in: "nothing was erased", "the drive is erased and holds no installer"
	Do   []string // what to do now, the best first
	Err  error    // the cause, for the log and the report
}

func (s *Stop) Error() string {
	if s.Why != "" {
		return s.What + ": " + s.Why
	}
	return s.What
}

func (s *Stop) Unwrap() error { return s.Err }

// StopFailed wraps err in a user-facing *Stop for part-building failures.
func StopFailed(what string, err error) error {
	s := &Stop{What: what, Left: "nothing half-written was left behind", Do: []string{"Start again: what is finished is kept."}, Err: err}
	switch {
	case errors.Is(err, syscall.ENOSPC):
		s.Why, s.Do = "there is no space left", []string{"Free some space, or use a larger drive, and start again."}
	case errors.Is(err, syscall.EIO), errors.Is(err, syscall.ENXIO), errors.Is(err, syscall.ENODEV):
		s.Why, s.Do = "the drive does not answer", []string{"Connect the drive directly to the Mac, not through a hub, and start again."}
	case err != nil:
		s.Why = strings.TrimSpace(err.Error())
	}
	return s
}
