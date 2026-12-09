package engine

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
