package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const sha = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

// The messages of the contract, as the design wrote them and as the library sends them.
var good = []string{
	`{"hao":1,"worker":"cache-rebuild","build":"STAMP"}`,
	`{"plan":[{"id":"read","unit":"bytes","total":7400000000,"weight":3},{"id":"layout","unit":"libraries","weight":20},{"id":"sign","weight":0.5}]}`,
	`{"at":"read","done":0}`,
	`{"at":"read","done":7400000000}`,
	`{"at":"layout","done":0,"total":3400}`,
	`{"at":"layout","done":1216,"item":"QuartzCore"}`,
	`{"log":"text","level":"info"}`,
	`{"log":"text"}`,
	`{"at":"layout","done":3400}`,
	`{"at":"sign"}`,
	`{"at":"sign","item":"dyld_shared_cache_x86_64"}`,
	`{"result":{"files":[{"path":"dyld_shared_cache_x86_64","size":1,"sha256":"` + sha + `"}],"counts":{"libraries":3400}}}`,
}

func TestTheContractsMessagesAreRead(t *testing.T) {
	var c Checker
	for _, line := range good {
		m, err := Parse([]byte(line))
		if err == nil {
			err = c.Next(m)
		}
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
	}
	res, ok := c.End.(*Result)
	if !ok || len(res.Files) != 1 || res.Files[0].Size != 1 || res.Counts["libraries"] != 3400 || c.Fraction() != 1 {
		t.Errorf("%+v %v", c.End, c.Fraction())
	}
	m, err := Parse([]byte(`{"stop":{"code":"input-differs","facts":{"file":"libobjc.A.dylib"}}}`))
	if s, ok := m.(*Stopped); err != nil || !ok || s.Code != "input-differs" || s.Facts["file"] != "libobjc.A.dylib" {
		t.Errorf("%+v %v", m, err)
	}
	m, _ = Parse([]byte(`{"log":"careful","level":"warn"}`))
	if l := m.(*Log); l.Level != work.Warn {
		t.Errorf("%+v", l)
	}
}

func TestWhatIsNotAMessageIsRefused(t *testing.T) {
	for _, line := range []string{
		``, `text`, `[]`, `1`, `null`, `{}`, `{"hello":1}`,
		`{"hao":1,"worker":"w","build":"b"} x`, `{"hao":1,"worker":"w","build":"b"}{"at":"a"}`,
		`{"hao":1,"worker":"w"}`, `{"hao":"1","worker":"w","build":"b"}`, `{"hao":1,"worker":"W","build":"b"}`,
		`{"hao":1,"worker":"w","build":"b","pid":7}`, `{"hao":1.0,"worker":"w","build":"b"}`, `{"hao":-1,"worker":"w","build":"b"}`,
		`{"hao":1,"worker":"w","build":"b","hao":1}`, `{"Hao":1,"worker":"w","build":"b"}`,
		`{"hao":1,"worker":"w","build":"` + strings.Repeat("b", 65) + `"}`,
		`{"plan":[]}`, `{"plan":{}}`, `{"plan":[{"id":"a"}]}`, `{"plan":[{"id":"a","weight":0}]}`, `{"plan":[{"id":"a","weight":-1}]}`,
		`{"plan":[{"id":"a","weight":"1"}]}`, `{"plan":[{"id":"a","weight":1e999}]}`, `{"plan":[{"id":"A","weight":1}]}`,
		`{"plan":[{"id":"a","weight":1},{"id":"a","weight":1}]}`, `{"plan":[{"id":"a","weight":1,"total":5}]}`,
		`{"plan":[{"id":"a","unit":"","weight":1}]}`, `{"plan":[{"id":"a","unit":"files","total":-1,"weight":1}]}`,
		`{"plan":[{"id":"a","unit":"files","total":1.5,"weight":1}]}`, `{"plan":[{"id":"a","weight":1,"speed":2}]}`,
		`{"plan":[{"id":"a","weight":1}],"more":1}`, `{"plan":[7]}`,
		`{"at":"a","done":-1}`, `{"at":"a","done":1.5}`, `{"at":"a","done":"1"}`, `{"at":"a","done":9223372036854775808}`,
		`{"at":"a","done":1,"speed":9}`, `{"at":"a","done":1,"done":2}`, `{"At":"a","done":1}`, `{"at":"a","Done":1}`,
		`{"at":"a","item":7}`, `{"at":"a","item":"` + strings.Repeat("x", 257) + `"}`, `{"at":"","done":1}`, `{"at":7}`,
		"{\"at\":\"a\",\"item\":\"\xff\"}", `{"at":"a","total":-5}`,
		`{"log":7}`, `{"log":"x","level":"loud"}`, `{"log":"` + strings.Repeat("x", 4097) + `"}`, `{"log":"x","at":"a"}`,
		`{"result":{}}`, `{"result":{"files":[]}}`, `{"result":{"files":{},"counts":{}}}`, `{"result":{"files":[],"counts":[]}}`,
		`{"result":{"files":[],"counts":{},"more":1}}`, `{"result":{"files":[{"path":"a","size":1}],"counts":{}}}`,
		`{"result":{"files":[{"path":"/a","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"../a","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a/./b","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a//b","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a/","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a\u001bb","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a","size":1,"sha256":"` + strings.ToUpper(sha) + `"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a","size":1,"sha256":"abc"}],"counts":{}}}`,
		`{"result":{"files":[{"path":"a","size":1,"sha256":"` + sha + `"},{"path":"a","size":1,"sha256":"` + sha + `"}],"counts":{}}}`,
		`{"result":{"files":[],"counts":{"n":1.5}}}`, `{"result":{"files":[],"counts":{"N":1}}}`, `{"result":{"files":[],"counts":{"n":"1"}}}`,
		`{"stop":{"code":"x"}}`, `{"stop":{"code":"X","facts":{}}}`, `{"stop":{"code":"x","facts":{"k":1}}}`, `{"stop":{"code":"x","facts":[]}}`,
		`{"stop":{"code":"x","facts":{},"more":1}}`, `{"stop":"x"}`, `{"stop":{"code":"x","facts":{"k":"` + strings.Repeat("v", 1025) + `"}}}`,
		`{"stop":{"code":"x","facts":{}},"result":{"files":[],"counts":{}}}`,
		`{"at":"a","done":1,"x":` + strings.Repeat("[", 20) + strings.Repeat("]", 20) + `}`,
	} {
		if m, err := Parse([]byte(line)); err == nil {
			t.Errorf("%s is read as %+v", line, m)
		}
	}
}

func TestTheOrderAndTheCountsAreChecked(t *testing.T) {
	const hello, twoPhases = `{"hao":1,"worker":"w","build":"b"}`, `{"plan":[{"id":"a","unit":"files","total":2,"weight":1},{"id":"b","weight":1}]}`
	const empty = `{"result":{"files":[],"counts":{}}}`
	for name, c := range map[string]struct {
		lines []string
		rule  string
	}{
		"no hello":              {[]string{twoPhases}, "order"},
		"hello twice":           {[]string{hello, hello}, "order"},
		"another version":       {[]string{`{"hao":2,"worker":"w","build":"b"}`}, "order"},
		"progress before plan":  {[]string{hello, `{"at":"a","done":0}`}, "order"},
		"result before plan":    {[]string{hello, empty}, "order"},
		"plan twice":            {[]string{hello, twoPhases, twoPhases}, "order"},
		"unknown phase":         {[]string{hello, twoPhases, `{"at":"c","done":0}`}, "order"},
		"a phase skipped":       {[]string{hello, twoPhases, `{"at":"b"}`}, "order"},
		"a phase again":         {[]string{hello, twoPhases, `{"at":"a","done":2}`, `{"at":"b"}`, `{"at":"a","done":2}`}, "order"},
		"back":                  {[]string{hello, twoPhases, `{"at":"a","done":2}`, `{"at":"a","done":1}`}, "counts"},
		"past the total":        {[]string{hello, twoPhases, `{"at":"a","done":3}`}, "counts"},
		"left before the total": {[]string{hello, twoPhases, `{"at":"a","done":1}`, `{"at":"b"}`}, "counts"},
		"total twice":           {[]string{hello, twoPhases, `{"at":"a","done":1,"total":2}`}, "counts"},
		"no count":              {[]string{hello, twoPhases, `{"at":"a"}`}, "counts"},
		"a count of nothing":    {[]string{hello, twoPhases, `{"at":"a","done":2}`, `{"at":"b","done":1}`}, "counts"},
		"result too early":      {[]string{hello, twoPhases, `{"at":"a","done":2}`, empty}, "counts"},
		"after the end":         {[]string{hello, twoPhases, `{"at":"a","done":2}`, `{"at":"b"}`, empty, `{"log":"x"}`}, "end"},
		"after a stop":          {[]string{hello, `{"stop":{"code":"x","facts":{}}}`, twoPhases}, "end"},
		"fine":                  {[]string{hello, `{"log":"x"}`, twoPhases, `{"at":"a","done":0}`, `{"at":"a","done":2,"item":"n"}`, `{"at":"b"}`, empty}, ""},
		"a stop at any time":    {[]string{hello, `{"stop":{"code":"bad-request","facts":{}}}`}, ""},
		"a total that comes later": {[]string{hello, `{"plan":[{"id":"a","unit":"files","weight":1}]}`, `{"at":"a","done":0}`, `{"at":"a","done":1,"total":3}`,
			`{"at":"a","done":3}`, empty}, ""},
		"a total below the count": {[]string{hello, `{"plan":[{"id":"a","unit":"files","weight":1}]}`, `{"at":"a","done":5}`, `{"at":"a","done":5,"total":3}`}, "counts"},
		"never a total":           {[]string{hello, `{"plan":[{"id":"a","unit":"files","weight":1}]}`, `{"at":"a","done":5}`, empty}, ""},
	} {
		var ck Checker
		var err error
		for i, line := range c.lines {
			var m Message
			if m, err = Parse([]byte(line)); err != nil {
				t.Fatalf("%s: %s: %v", name, line, err)
			}
			if err = ck.Next(m); err != nil && i != len(c.lines)-1 {
				t.Fatalf("%s: stopped at %s: %v", name, line, err)
			}
		}
		var f *Fault
		if errors.As(err, &f); (c.rule == "") != (err == nil) || f != nil && f.Rule != c.rule {
			t.Errorf("%s: %v, want the rule %q", name, err, c.rule)
		}
	}
}

// encode writes M as the line it was read from, for the fuzz tests.
func encode(m Message) []byte {
	var v any
	switch m := m.(type) {
	case *Hello:
		v = map[string]any{"hao": m.Version, "worker": m.Worker, "build": m.Build}
	case Plan:
		var list []map[string]any
		for _, p := range m {
			e := map[string]any{"id": p.ID, "weight": p.Weight}
			if p.Unit != "" {
				e["unit"] = p.Unit
			}
			if p.Total != Unknown {
				e["total"] = p.Total
			}
			list = append(list, e)
		}
		v = map[string]any{"plan": list}
	case *At:
		e := map[string]any{"at": m.Phase}
		if m.Counted {
			e["done"] = m.Done
		}
		if m.Total != Unknown {
			e["total"] = m.Total
		}
		if m.Item != "" {
			e["item"] = m.Item
		}
		v = e
	case *Log:
		v = map[string]any{"log": m.Text, "level": [...]string{"info", "warn", "error"}[m.Level]}
	case *Result:
		files := []map[string]any{}
		for _, f := range m.Files {
			files = append(files, map[string]any{"path": f.Path, "size": f.Size, "sha256": f.SHA256})
		}
		v = map[string]any{"result": map[string]any{"files": files, "counts": m.Counts}}
	case *Stopped:
		v = map[string]any{"stop": map[string]any{"code": m.Code, "facts": m.Facts}}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// FuzzParse: no line makes the reader fail in another way than by saying no, and what it reads is what was written:
// written again and read again it is the same message.
func FuzzParse(f *testing.F) {
	for _, line := range good {
		f.Add([]byte(line))
	}
	f.Add([]byte(`{"stop":{"code":"input-differs","facts":{"file":"libobjc.A.dylib"}}}`))
	f.Add([]byte(`{"at":"a","done":1,"done":2}`))
	f.Add([]byte("{\"at\":\"a\",\"item\":\"\\ud800 \xff\"}"))
	f.Fuzz(func(t *testing.T, line []byte) {
		m, err := Parse(line)
		if err != nil {
			if m != nil {
				t.Fatalf("an error and a message: %v %+v", err, m)
			}
			return
		}
		if a, ok := m.(*At); ok && a.Item != "" && strings.ContainsRune(a.Item, '�') {
			return // an escape that is no character is read as U+FFFD, which writes back as itself
		}
		again, err := Parse(encode(m))
		if err != nil || !reflect.DeepEqual(m, again) {
			t.Fatalf("%s\nread as      %#v\nwritten as   %s\nread again as %#v (%v)", line, m, encode(m), again, err)
		}
	})
}

// FuzzSession: whatever a worker writes, the checker never lets the count pass the total or the fraction go back, takes
// nothing after the end, and takes a result only when every phase has run to its total.
func FuzzSession(f *testing.F) {
	f.Add([]byte(strings.Join(good, "\n")))
	f.Add([]byte(strings.Join(good[:6], "\n") + "\n" + `{"stop":{"code":"stopped","facts":{}}}`))
	f.Add([]byte(good[0] + "\n" + `{"plan":[{"id":"a","unit":"files","weight":1e-9},{"id":"b","unit":"bytes","total":0,"weight":1e12}]}` + "\n" +
		`{"at":"a","done":9223372036854775807}` + "\n" + `{"at":"b","done":0}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var c Checker
		last := 0.0
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			m, err := Parse(line)
			if err != nil {
				return
			}
			ended := c.End != nil
			if err := c.Next(m); err != nil {
				var fault *Fault
				if !errors.As(err, &fault) || fault.Rule == "" {
					t.Fatalf("%v is not a fault with a rule", err)
				}
				return
			}
			if ended {
				t.Fatalf("%s was taken after the end", line)
			}
			fr := c.Fraction()
			if fr < last || fr < 0 || fr > 1 || fr != fr {
				t.Fatalf("the fraction went from %v to %v at %s", last, fr, line)
			}
			last = fr
			if c.Total != Unknown && c.Done > c.Total {
				t.Fatalf("%d of %d at %s", c.Done, c.Total, line)
			}
			if _, ok := c.End.(*Result); ok {
				if c.Hello == nil || c.Plan == nil || c.Phase != len(c.Plan)-1 || c.Total != Unknown && c.Done != c.Total {
					t.Fatalf("a result was taken at phase %d of %d, %d of %d", c.Phase+1, len(c.Plan), c.Done, c.Total)
				}
			}
		}
	})
}
