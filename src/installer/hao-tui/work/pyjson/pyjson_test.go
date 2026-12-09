package pyjson

import "testing"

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
