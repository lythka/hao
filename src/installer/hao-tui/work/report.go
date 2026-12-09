package work

import (
	"io"
	"math"
	"sync"
)

// Report is how a step says how far it is. Its methods may be called from several goroutines.
type Report struct {
	run  *Run
	step StepID

	mu          sync.Mutex
	phase, item string
	unit        string    // what the running phase counts; empty: bytes
	phases, at  int       // how many phases the step has, and which one runs (from 0)
	weights     []float64 // each phase's share of the step's time; nil: the same for each
	done, total int64
	phaseBytes  int64   // peak byte-unit count in the current phase
	totalBytes  int64   // completed byte-unit counts across earlier phases
	strict      bool    // the step weighs its phases or names a unit: its fraction never goes back and is whole only at its end
	sent        float64 // the largest fraction said so far
	note        string
	kept        bool
}

// Phases says how many counted phases the step has, such as downloading and then checking. Each is the same share of the
// step. Without it there is one.
func (p *Report) Phases(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phases, p.at, p.weights = max(1, n), -1, nil
}

// Weigh says the step's counted phases by the share of the step's time each takes, measured: Weigh(3, 20, 1) is three
// phases, the second twenty times the third. Phase and PhaseOf begin them in this order. Any unit will do; a share
// that is not more than zero counts as none.
//
// A step that weighs its phases, or begins one with PhaseOf, also promises what the bar needs: its fraction never goes
// back, and it is whole only when the step has ended. A step that uses neither is counted as it always was.
func (p *Report) Weigh(shares ...float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.strict = true
	p.phases, p.at, p.weights = max(1, len(shares)), -1, nil
	sum := 0.0
	for _, w := range shares {
		sum += max(w, 0)
	}
	if sum > 0 && !math.IsInf(sum, 0) && !math.IsNaN(sum) {
		p.weights = make([]float64, len(shares))
		for i, w := range shares {
			p.weights[i] = max(w, 0) / sum
		}
	}
}

// Phase begins the next counted phase, TOTAL bytes long (0: not known).
func (p *Report) Phase(name string, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.begin(name, "", total)
}

// PhaseOf begins the next counted phase, which counts TOTAL of UNIT: "libraries", "shaders", "files" (0: not known).
// An empty unit is bytes.
func (p *Report) PhaseOf(name, unit string, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.strict = true
	p.begin(name, unit, total)
}

// begin begins the next phase; p.mu is held.
func (p *Report) begin(name, unit string, total int64) {
	p.totalBytes += p.phaseBytes
	p.phaseBytes = 0
	p.phase, p.unit, p.done, p.total = name, unit, 0, total
	p.at = min(p.at+1, p.phases-1)
	if p.phases == 1 {
		p.at = 0
	}
	p.send()
}

// Item names the file or part the step is on.
func (p *Report) Item(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.item = name
	p.send()
}

// Add counts N more bytes of the phase: bytes that are on the disk, or were hashed.
func (p *Report) Add(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done += n
	if p.unit == "" && p.done > p.phaseBytes {
		p.phaseBytes = p.done
	}
	p.send()
}

// Set is the count itself, for a tool that says how far it is.
func (p *Report) Set(done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done, p.total = done, total
	if p.unit == "" && done > p.phaseBytes {
		p.phaseBytes = done
	}
	p.send()
}

func (p *Report) reportedBytes() int64 {
	return p.totalBytes + p.phaseBytes
}

// Span runs FN as a timed sub-step of this step and emits a Span event with its measured resource usage.
func (p *Report) Span(substep string, fn func() error) error {
	if p == nil || p.run == nil || p.run.job == nil {
		return fn()
	}
	j := p.run.job
	start := j.now()
	p.mu.Lock()
	beforeBytes := p.reportedBytes()
	p.mu.Unlock()
	sp := j.sampler.openSpan(start)
	err := fn()
	end := j.now()
	p.mu.Lock()
	deltaBytes := max(int64(0), p.reportedBytes()-beforeBytes)
	p.mu.Unlock()
	state := Done
	if err != nil {
		if p.run.ctx.Err() != nil {
			state = Stopped
		} else {
			state = Failed
		}
	}
	j.put(Span{
		Step:    p.step,
		Substep: substep,
		State:   state,
		Start:   start,
		At:      end,
		Metrics: sp.finish(end, deltaBytes),
	})
	return err
}

// RecordSpan records an externally measured sub-step (for example, forwarded from the root helper).
func (p *Report) RecordSpan(s Span) {
	if p == nil || p.run == nil || p.run.job == nil {
		return
	}
	if s.Step == "" {
		s.Step = p.step
	}
	p.run.job.put(s)
}

// Note is what the step made, shown once it has ended.
func (p *Report) Note(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note = text
}

// Keep says an earlier run did this step and its result was checked: it ends as Kept.
func (p *Report) Keep() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kept = true
}

// Log adds a line to the log.
func (p *Report) Log(level Level, text string) {
	p.run.job.put(Line{Step: p.step, Level: level, Text: text, At: p.run.job.now()})
}

// Run is the job, for a question or an Undo from inside a step.
func (p *Report) Run() *Run { return p.run }

// send reports the state; p.mu is held.
func (p *Report) send() {
	e := Progress{Step: p.step, Phase: p.phase, Item: p.item, Done: p.done, Total: p.total, Unit: p.unit, At: p.run.job.now()}
	part := 0.0
	if p.total > 0 {
		part = min(1, float64(p.done)/float64(p.total))
		if p.strict {
			part = max(0, part)
		}
	}
	at := max(0, p.at)
	before, share := float64(at)/float64(p.phases), 1/float64(p.phases)
	if p.weights != nil {
		before, share = 0, p.weights[at]
		for _, w := range p.weights[:at] {
			before += w
		}
	}
	e.Fraction = before + share*part
	if p.strict {
		// What the step has said stays said, and it is whole only when it has ended: a count that starts again, or a
		// last phase at its total, must not move the bar back or fill it early.
		p.sent = max(p.sent, min(e.Fraction, almost))
		e.Fraction = p.sent
	}
	p.run.job.put(e)
}

// almost is the largest fraction of a step that still runs and promised not to be whole before its end. It is far
// enough from 1 that a board's sum over many steps cannot round up to 1 either.
const almost = 1 - 1e-6

// Writer counts what W has taken.
func (p *Report) Writer(w io.Writer) io.Writer { return counted{w: w, p: p} }

// Reader counts what is read from R.
func (p *Report) Reader(r io.Reader) io.Reader { return counted{r: r, p: p} }

type counted struct {
	w io.Writer
	r io.Reader
	p *Report
}

func (c counted) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.p.Add(int64(n))
	return n, err
}

func (c counted) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	if n > 0 {
		c.p.Add(int64(n))
	}
	return n, err
}
