package work

import (
	"io"
	"sync"
)

// Report is how a step says how far it is. Its methods may be called from several goroutines.
type Report struct {
	run  *Run
	step StepID

	mu          sync.Mutex
	phase, item string
	phases, at  int // how many phases the step has, and which one runs (from 0)
	done, total int64
	note        string
	kept        bool
}

// Phases says how many counted phases the step has, such as downloading and then checking. Each is the same share of the
// step. Without it there is one.
func (p *Report) Phases(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phases, p.at = max(1, n), -1
}

// Phase begins the next counted phase, TOTAL bytes long (0: not known).
func (p *Report) Phase(name string, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phase, p.done, p.total = name, 0, total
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
	p.send()
}

// Set is the count itself, for a tool that says how far it is.
func (p *Report) Set(done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done, p.total = done, total
	p.send()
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
	e := Progress{Step: p.step, Phase: p.phase, Item: p.item, Done: p.done, Total: p.total, At: p.run.job.now()}
	part := 0.0
	if p.total > 0 {
		part = min(1, float64(p.done)/float64(p.total))
	}
	e.Fraction = (float64(max(0, p.at)) + part) / float64(p.phases)
	p.run.job.put(e)
}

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
