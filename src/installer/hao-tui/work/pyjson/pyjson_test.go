package pyjson

import (
	"encoding/json"
	"os/exec"
	"testing"
)

// The expected texts are what Python 3.12 prints for json.dumps of the same value.
func TestDumpsAsPython(t *testing.T) {
	v, err := Decode([]byte(`{"b": [1, 2.5, "é\n", null, true], "a": {"z": 18446743523953737728, "y": {}}, "c": []}`))
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*Object)
	for _, c := range []struct {
		indent int
		sorted bool
		want   string
	}{
		{-1, false, `{"b": [1, 2.5, "\u00e9\n", null, true], "a": {"z": 18446743523953737728, "y": {}}, "c": []}`},
		{-1, true, `{"a": {"y": {}, "z": 18446743523953737728}, "b": [1, 2.5, "\u00e9\n", null, true], "c": []}`},
		{1, false, "{\n \"b\": [\n  1,\n  2.5,\n  \"\\u00e9\\n\",\n  null,\n  true\n ],\n \"a\": {\n  \"z\": 18446743523953737728,\n  \"y\": {}\n },\n \"c\": []\n}"},
	} {
		if got := string(Dumps(o, c.indent, c.sorted)); got != c.want {
			t.Errorf("indent %d sorted %v:\n%s\nPython:\n%s", c.indent, c.sorted, got, c.want)
		}
	}
	o.Set("a", "again").Set("d", New())
	o.Del("c")
	if got := string(Dumps(o, -1, false)); got != `{"b": [1, 2.5, "\u00e9\n", null, true], "a": "again", "d": {}}` {
		t.Error("a key that is set again does not keep its place, or a new one is not last: " + got)
	}
	copied := Clone(v).(*Object)
	copied.Obj("d").Set("x", "y")
	if o.Obj("d").Has("x") || !Equal(v, v) || Equal(v, copied) {
		t.Error("a copy shares an object with its source, or equality is wrong")
	}
	if _, err := Decode([]byte(`{} {}`)); err == nil {
		t.Error("two values were read as one")
	}
}

func TestDumpsIsPythons(t *testing.T) {
	in := `{"b": [1, 2.5, {"z": null, "a": true}], "a": "é\u0001\"\\\n😀", "e": {}, "l": [], "f": 1e16, "g": 0.00001, "h": 100.0, "i": -3}`
	v, err := Decode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n \"b\": [\n  1,\n  2.5,\n  {\n   \"z\": null,\n   \"a\": true\n  }\n ],\n \"a\": \"\\u00e9\\u0001\\\"\\\\\\n\\ud83d\\ude00\",\n \"e\": {},\n \"l\": [],\n \"f\": 1e+16,\n \"g\": 1e-05,\n \"h\": 100.0,\n \"i\": -3\n}"
	if got := string(Dumps(v, 1, false)); got != want {
		t.Errorf("indent:\n got %s\nwant %s", got, want)
	}
}

// TestAgainstPython asks the Python on this Mac, when there is one.
func TestAgainstPython(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	in := `{"k": [0.1, 123456789012345680.0, 1.5e-7, 12345.678, 5e-324, 2, "a\u007f\u0080\u2028"], "o": {"y": 1, "x": {"q": []}}}`
	for _, c := range []struct {
		code   string
		indent int
		sorted bool
	}{
		{"json.dumps(v, indent=1)", 1, false},
		{"json.dumps(v, indent=1, sort_keys=True)", 1, true},
		{"json.dumps(v)", -1, false},
	} {
		want, err := exec.Command(py, "-I", "-c", "import json,sys;v=json.loads(sys.argv[1]);sys.stdout.write("+c.code+")", in).Output()
		if err != nil {
			t.Fatal(err)
		}
		v, _ := Decode([]byte(in))
		if got := Dumps(v, c.indent, c.sorted); string(got) != string(want) {
			t.Errorf("%s:\n got %s\nwant %s", c.code, got, want)
		}
	}
}

func TestDumpsSortedAndDEL(t *testing.T) {
	// json.dumps({'b': [1, 2.5, True, None, 'é\n"\\\x7f😀'], 'a': {}, 'c': []}, sort_keys=True) and with indent=1
	v, err := Decode([]byte(`{"b": [1, 2.5, true, null, "é\n\"\\\u007f😀"], "a": {}, "c": []}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a": {}, "b": [1, 2.5, true, null, "\u00e9\n\"\\\u007f\ud83d\ude00"], "c": []}`
	if got := string(Dumps(v, -1, true)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	want = "{\n \"b\": [\n  1,\n  2.5,\n  true,\n  null,\n  \"\\u00e9\\n\\\"\\\\\\u007f\\ud83d\\ude00\"\n ],\n \"a\": {},\n \"c\": []\n}"
	if got := string(Dumps(v, 1, false)); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestEqualNumbersAndMarshalJSON(t *testing.T) {
	dec := func(s string) any { v, _ := Decode([]byte(s)); return v }
	if Equal(dec("18446743523953737728"), dec("18446743523953737729")) {
		t.Error("whole numbers past 2^53 were rounded together")
	}
	if !Equal(dec("1"), dec("1.0")) || !Equal(1, dec("1")) || !Equal(uint64(18446743523953737729), dec("18446743523953737729")) {
		t.Error("equal numbers did not compare equal")
	}
	if !Equal(dec(`{"a": 1, "b": [2]}`), dec(`{"b": [2], "a": 1}`)) || Equal(dec(`{"a": 1}`), dec(`{"a": 1, "b": null}`)) {
		t.Error("object equality failed")
	}
	o := New().Set("z", uint64(18446743523953737729)).Set("a", 1)
	raw, err := json.Marshal(o)
	if err != nil || string(raw) != `{"z":18446743523953737729,"a":1}` {
		t.Errorf("MarshalJSON = %q, %v", raw, err)
	}
}
