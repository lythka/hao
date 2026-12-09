package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The sizes of the contract (src/worker/README.md). The C library keeps to them, so a message beyond one is not from it.
const (
	MaxLine   = 4 << 20 // bytes of one message
	maxID     = 64
	maxItem   = 256
	maxLog    = 4096
	maxFact   = 1024
	maxFacts  = 32
	maxPath   = 1024
	maxPhases = 1024
	maxCounts = 256
	maxDepth  = 6
)

// Version is the "hao" number of the hello this app understands.
const Version = 1

// Unknown is a total that was not given.
const Unknown = -1

// A Message is one line a worker wrote: *Hello, Plan, *At, *Log, *Result or *Stopped.
type Message any

// Hello is the first message.
type Hello struct {
	Version       int
	Worker, Build string
}

// PlanPhase is one phase of a worker's plan.
type PlanPhase struct {
	ID     string
	Unit   string  // what it counts; empty: nothing is counted
	Total  int64   // Unknown: not given
	Weight float64 // its share of the time
}

// Plan is the second message: every phase, in order.
type Plan []PlanPhase

// At says how far a phase is.
type At struct {
	Phase   string
	Done    int64
	Counted bool  // Done was given
	Total   int64 // Unknown: not given in this message
	Item    string
}

// Log is a line for the log.
type Log struct {
	Text  string
	Level work.Level
}

// File is one file of a result, PATH below the worker's folder.
type File struct {
	Path   string
	Size   int64
	SHA256 string
}

// Result is what a worker made. From Run, every file was read back and is what it says.
type Result struct {
	Files  []File
	Counts map[string]int64
}

// Stopped is a worker's own stop: its code and facts. Run returns the words for it as a *work.Stop, whose cause this is.
type Stopped struct {
	Code  string
	Facts map[string]string
}

func (s *Stopped) Error() string { return fmt.Sprintf("the worker stopped: %s %v", s.Code, s.Facts) }

// Fault is a worker that broke the contract: which rule, and how. Run returns it as the cause of a *work.Stop.
type Fault struct {
	Rule   string // "message", "order", "counts", "plan", "end", "files", "flood", "left-running", "silent", "words"
	Detail string
}

func (f *Fault) Error() string { return "the worker broke the contract (" + f.Rule + "): " + f.Detail }

func fault(rule, format string, a ...any) *Fault {
	return &Fault{Rule: rule, Detail: fmt.Sprintf(format, a...)}
}

var (
	idForm  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	shaForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func isID(s string) bool { return len(s) <= maxID && idForm.MatchString(s) }

// tree reads LINE as one JSON value: objects as map[string]any, numbers as json.Number. It refuses what a careless
// reader lets through: bytes that are not UTF-8, a field given twice, anything after the value, deep nesting.
func tree(line []byte) (any, error) {
	if !utf8.Valid(line) {
		return nil, errors.New("not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	v, err := value(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more after the message")
	}
	return v, nil
}

func value(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("not JSON")
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth >= maxDepth {
		return nil, errors.New("nested too deep")
	}
	switch d {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, errors.New("not JSON")
			}
			key, _ := k.(string)
			if _, twice := obj[key]; twice {
				return nil, fmt.Errorf("the field %q is given twice", key)
			}
			if obj[key], err = value(dec, depth+1); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, errors.New("not JSON")
		}
		return obj, nil
	case '[':
		list := []any{}
		for dec.More() {
			v, err := value(dec, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, errors.New("not JSON")
		}
		return list, nil
	}
	return nil, errors.New("not JSON")
}

// fields is an object being taken apart: every field must be taken, and of the right kind.
type fields struct {
	obj  map[string]any
	what string
	err  error
}

func (f *fields) fail(format string, a ...any) {
	if f.err == nil {
		f.err = fmt.Errorf(f.what+": "+format, a...)
	}
}

func (f *fields) take(key string, required bool) (any, bool) {
	v, ok := f.obj[key]
	delete(f.obj, key)
	if !ok && required {
		f.fail("no %q", key)
	}
	return v, ok
}

func (f *fields) text(key string, max int, required bool) string {
	v, ok := f.take(key, required)
	if !ok {
		return ""
	}
	s, isText := v.(string)
	if !isText {
		f.fail("%q is not text", key)
	} else if len(s) > max {
		f.fail("%q is longer than %d bytes", key, max)
	}
	return s
}

func (f *fields) id(key string) string {
	s := f.text(key, maxID, true)
	if f.err == nil && !isID(s) {
		f.fail("%q is not lower-case letters, digits and -", key)
	}
	return s
}

// whole is a whole number that is not negative; OK is false when the field is not there.
func (f *fields) whole(key string, required bool) (n int64, ok bool) {
	v, ok := f.take(key, required)
	if !ok {
		return 0, false
	}
	n, err := wholeNumber(v)
	if err != nil {
		f.fail("%q is %v", key, err)
	}
	return n, true
}

func wholeNumber(v any) (int64, error) {
	num, isNumber := v.(json.Number)
	if !isNumber {
		return 0, errors.New("not a number")
	}
	n, err := strconv.ParseInt(string(num), 10, 64)
	if err != nil || n < 0 || strings.HasPrefix(string(num), "-") {
		return 0, errors.New("not a whole number from 0 up")
	}
	return n, nil
}

// done says that every field was taken.
func (f *fields) done() error {
	if f.err != nil {
		return f.err
	}
	for k := range f.obj {
		return fmt.Errorf("%s: the field %q is not one of the contract's", f.what, k)
	}
	return nil
}

func object(v any, what string) (*fields, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not an object", what)
	}
	return &fields{obj: obj, what: what}, nil
}

// Parse reads one line as a message, strictly: exactly the fields of the contract, each of its kind and size.
func Parse(line []byte) (Message, error) {
	if len(line) > MaxLine {
		return nil, fmt.Errorf("a line of more than %d bytes", MaxLine)
	}
	v, err := tree(line)
	if err != nil {
		return nil, err
	}
	top, err := object(v, "the message")
	if err != nil {
		return nil, err
	}
	var m Message
	switch {
	case has(top.obj, "hao"):
		top.what = "hello"
		n, _ := top.whole("hao", true)
		h := &Hello{Version: int(min(n, math.MaxInt32)), Worker: top.id("worker"), Build: top.text("build", maxID, true)}
		m = h
	case has(top.obj, "plan"):
		m, err = plan(top)
	case has(top.obj, "at"):
		top.what = "at"
		a := &At{Phase: top.id("at"), Total: Unknown, Item: top.text("item", maxItem, false)}
		a.Done, a.Counted = top.whole("done", false)
		if n, ok := top.whole("total", false); ok {
			a.Total = n
		}
		m = a
	case has(top.obj, "log"):
		top.what = "log"
		l := &Log{Text: top.text("log", maxLog, true)}
		switch level := top.text("level", maxID, false); level {
		case "", "info":
		case "warn":
			l.Level = work.Warn
		case "error":
			l.Level = work.Error
		default:
			top.fail("the level %q is not info, warn or error", level)
		}
		m = l
	case has(top.obj, "result"):
		m, err = result(top)
	case has(top.obj, "stop"):
		m, err = stop(top)
	default:
		return nil, errors.New("not one of the contract's messages")
	}
	if err == nil {
		err = top.done()
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func has(obj map[string]any, key string) bool {
	_, ok := obj[key]
	return ok
}

func plan(top *fields) (Message, error) {
	v, _ := top.take("plan", true)
	list, ok := v.([]any)
	if !ok || len(list) == 0 || len(list) > maxPhases {
		return nil, fmt.Errorf("plan: not a list of 1 to %d phases", maxPhases)
	}
	var out Plan
	seen := map[string]bool{}
	for i, e := range list {
		f, err := object(e, fmt.Sprintf("plan: phase %d", i+1))
		if err != nil {
			return nil, err
		}
		p := PlanPhase{ID: f.id("id"), Total: Unknown}
		if _, counted := f.obj["unit"]; counted {
			p.Unit = f.id("unit")
		}
		if n, ok := f.whole("total", false); ok {
			p.Total = n
			if p.Unit == "" {
				f.fail("a total without a unit")
			}
		}
		w, _ := f.take("weight", true)
		num, _ := w.(json.Number)
		p.Weight, err = strconv.ParseFloat(string(num), 64)
		if err != nil || !(p.Weight > 0) || p.Weight > 1e12 {
			f.fail("the weight is not a number above 0")
		}
		if seen[p.ID] {
			f.fail("%q is in the plan twice", p.ID)
		}
		seen[p.ID] = true
		if err := f.done(); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func result(top *fields) (Message, error) {
	v, _ := top.take("result", true)
	f, err := object(v, "result")
	if err != nil {
		return nil, err
	}
	r := &Result{Counts: map[string]int64{}}
	files, _ := f.take("files", true)
	list, ok := files.([]any)
	if !ok {
		f.fail(`"files" is not a list`)
	}
	seen := map[string]bool{}
	for i, e := range list {
		ff, err := object(e, fmt.Sprintf("result: file %d", i+1))
		if err != nil {
			return nil, err
		}
		file := File{Path: ff.text("path", maxPath, true), SHA256: ff.text("sha256", 64, true)}
		file.Size, _ = ff.whole("size", true)
		if err := ff.done(); err != nil {
			return nil, err
		}
		if !plainPath(file.Path) {
			return nil, fmt.Errorf("result: %q is not a plain path below the folder", file.Path)
		}
		if !shaForm.MatchString(file.SHA256) {
			return nil, fmt.Errorf("result: the sha256 of %q is not 64 lower-case hexadecimal digits", file.Path)
		}
		if seen[file.Path] {
			return nil, fmt.Errorf("result: %q is given twice", file.Path)
		}
		seen[file.Path] = true
		r.Files = append(r.Files, file)
	}
	counts, _ := f.take("counts", true)
	obj, ok := counts.(map[string]any)
	if !ok || len(obj) > maxCounts {
		f.fail(`"counts" is not an object of at most %d counts`, maxCounts)
	}
	for k, v := range obj {
		n, err := wholeNumber(v)
		if err != nil || !isID(k) {
			return nil, fmt.Errorf("result: the count %q is not a name and a whole number", k)
		}
		r.Counts[k] = n
	}
	return r, f.done()
}

// plainPath reports a relative path with no empty part, no "." and no "..", and nothing that is not printable.
func plainPath(p string) bool {
	if p == "" || len(p) > maxPath || p != clean(p) {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func stop(top *fields) (Message, error) {
	v, _ := top.take("stop", true)
	f, err := object(v, "stop")
	if err != nil {
		return nil, err
	}
	s := &Stopped{Code: f.id("code"), Facts: map[string]string{}}
	facts, _ := f.take("facts", true)
	obj, ok := facts.(map[string]any)
	if !ok || len(obj) > maxFacts {
		f.fail(`"facts" is not an object of at most %d facts`, maxFacts)
	}
	for k, v := range obj {
		text, isText := v.(string)
		if !isText || !isID(k) || len(text) > maxFact {
			return nil, fmt.Errorf("stop: the fact %q is not a name and text of at most %d bytes", k, maxFact)
		}
		s.Facts[k] = clean(text)
	}
	return s, f.done()
}

// clean keeps what can be shown: nothing a worker names may move the app's cursor or change its colours.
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

// Checker follows one worker's messages and says when one breaks the contract: the hello, then the plan, then the
// phases in the plan's order with counts that only grow and end at their totals, then one end and nothing after it.
type Checker struct {
	Hello *Hello
	Plan  Plan
	Phase int   // the running phase's place in the plan; -1 before the first
	Done  int64 // its count
	Total int64 // its total, or Unknown
	Item  string
	End   Message // *Result or *Stopped, once it came

	started bool
}

// Next takes the next message. A *Fault is returned for one that breaks the contract; nothing is taken after it.
func (c *Checker) Next(m Message) error {
	if !c.started {
		c.started, c.Phase, c.Total = true, -1, Unknown
	}
	if c.End != nil {
		return fault("end", "a message after the end")
	}
	if h, ok := m.(*Hello); ok {
		if c.Hello != nil {
			return fault("order", "a second hello")
		}
		if h.Version != Version {
			return fault("order", "the hello is of version %d, this app reads %d", h.Version, Version)
		}
		c.Hello = h
		return nil
	}
	if c.Hello == nil {
		return fault("order", "the first message is not the hello")
	}
	switch m := m.(type) {
	case Plan:
		if c.Plan != nil {
			return fault("order", "a second plan")
		}
		c.Plan = m
	case *Stopped:
		c.End = m
	case *Log:
	case *At:
		if c.Plan == nil {
			return fault("order", "progress before the plan")
		}
		return c.at(m)
	case *Result:
		if c.Plan == nil {
			return fault("order", "a result before the plan")
		}
		if c.Phase != len(c.Plan)-1 {
			return fault("counts", "a result before every phase has run: %d of %d", c.Phase+1, len(c.Plan))
		}
		if err := c.leave(); err != nil {
			return err
		}
		c.End = m
	default:
		return fault("message", "not a message")
	}
	return nil
}

// leave says whether the running phase may end: a phase with a total ends at it.
func (c *Checker) leave() error {
	if c.Phase >= 0 && c.Total != Unknown && c.Done != c.Total {
		return fault("counts", "the phase %s ended at %d of %d", c.Plan[c.Phase].ID, c.Done, c.Total)
	}
	return nil
}

func (c *Checker) at(m *At) error {
	next := c.Phase + 1
	switch {
	case c.Phase >= 0 && c.Plan[c.Phase].ID == m.Phase:
	case next < len(c.Plan) && c.Plan[next].ID == m.Phase:
		if err := c.leave(); err != nil {
			return err
		}
		c.Phase, c.Done, c.Total, c.Item = next, 0, c.Plan[next].Total, ""
	default:
		return fault("order", "the phase %q is not the running one or the next of the plan", m.Phase)
	}
	p := c.Plan[c.Phase]
	if p.Unit == "" {
		if m.Counted || m.Total != Unknown {
			return fault("counts", "the phase %s counts nothing and gave a count", p.ID)
		}
	} else {
		if !m.Counted {
			return fault("counts", "the phase %s gave no count", p.ID)
		}
		if m.Done < c.Done {
			return fault("counts", "the phase %s went back from %d to %d", p.ID, c.Done, m.Done)
		}
		if m.Total != Unknown {
			if c.Total != Unknown {
				return fault("counts", "the phase %s gave its total twice", p.ID)
			}
			c.Total = m.Total
		}
		if c.Total != Unknown && m.Done > c.Total {
			return fault("counts", "the phase %s is at %d of %d", p.ID, m.Done, c.Total)
		}
		c.Done = m.Done
	}
	if m.Item != "" {
		c.Item = clean(m.Item)
	}
	return nil
}

// Fraction is how far the worker is by its plan's weights, 0 to 1: finished phases whole, the running one by its
// count, and 1 with the result.
func (c *Checker) Fraction() float64 {
	if _, ok := c.End.(*Result); ok {
		return 1
	}
	var all, have float64
	for i, p := range c.Plan {
		all += p.Weight
		switch {
		case i < c.Phase:
			have += p.Weight
		case i == c.Phase && c.Total > 0:
			have += p.Weight * float64(c.Done) / float64(c.Total)
		}
	}
	if all == 0 {
		return 0
	}
	return have / all
}
