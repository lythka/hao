package pyjson

import (
	"os/exec"
	"testing"
)

func TestDumpsIsPythons(t *testing.T) {
	in := `{"b": [1, 2.5, {"z": null, "a": true}], "a": "é\u0001\"\\\n😀", "e": {}, "l": [], "f": 1e16, "g": 0.00001, "h": 100.0, "i": -3}`
	v, err := Decode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, want string
		style      Style
	}{
		{"indent", "{\n \"b\": [\n  1,\n  2.5,\n  {\n   \"z\": null,\n   \"a\": true\n  }\n ],\n \"a\": \"\\u00e9\\u0001\\\"\\\\\\n\\ud83d\\ude00\",\n \"e\": {},\n \"l\": [],\n \"f\": 1e+16,\n \"g\": 1e-05,\n \"h\": 100.0,\n \"i\": -3\n}", Style{Indent: 1}},
		{"compact sorted", `{"a":"\u00e9\u0001\"\\\n\ud83d\ude00","b":[1,2.5,{"a":true,"z":null}],"e":{},"f":1e+16,"g":1e-05,"h":100.0,"i":-3,"l":[]}`, Style{Indent: -1, Sort: true, Compact: true}},
	} {
		got, err := Encode(v, c.style)
		if err != nil || string(got) != c.want {
			t.Errorf("%s:\n got %s\nwant %s (%v)", c.name, got, c.want, err)
		}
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
		code  string
		style Style
	}{
		{"json.dumps(v, indent=1)", Style{Indent: 1}},
		{"json.dumps(v, indent=1, sort_keys=True)", Style{Indent: 1, Sort: true}},
		{"json.dumps(v, sort_keys=True, separators=(',', ':'))", Style{Indent: -1, Sort: true, Compact: true}},
		{"json.dumps(v)", Style{Indent: -1}},
	} {
		want, err := exec.Command(py, "-I", "-c", "import json,sys;v=json.loads(sys.argv[1]);sys.stdout.write("+c.code+")", in).Output()
		if err != nil {
			t.Fatal(err)
		}
		v, _ := Decode([]byte(in))
		got, err := Encode(v, c.style)
		if err != nil || string(got) != string(want) {
			t.Errorf("%s:\n got %s\nwant %s (%v)", c.code, got, want, err)
		}
	}
}
