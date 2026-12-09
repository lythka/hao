package cryptex

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// The checks here ask the Python modules the step is made from for their answer to the same question.

func python3(t *testing.T, paths []string, code string, args ...string) []byte {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	head := "import json, sys\n"
	for _, p := range paths {
		abs, _ := filepath.Abs(filepath.Join(repoTop, p))
		head += "sys.path.insert(0, " + string(mustJSON(abs)) + ")\n"
	}
	out, err := exec.Command(py, append([]string{"-I", "-B", "-c", head + code}, args...)...).Output()
	if err != nil {
		var exit *exec.ExitError
		errors.As(err, &exit)
		t.Fatalf("python: %v %s", err, exit.Stderr)
	}
	return out
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestSpecAgreesWithPython(t *testing.T) {
	valid := map[string]any{"format": 1, "build": "26B131", "source_cache_uuid": sourceUUID, "cache_uuid": strings.ToUpper(familyUUID),
		"files": map[string]any{cachefix.Stem: strings.Repeat("ab", 32), cachefix.Stem + ".01": strings.Repeat("cd", 32)},
		"rows":  rowsWith(map[string]any{"builder": "b", "catalog": "c", "guest_one": "g"}), "features": "fold-in_26B131", "space_bytes": 55000000000}
	change := func(key string, value any) map[string]any {
		out := map[string]any{}
		for k, v := range valid {
			out[k] = v
		}
		if value == nil {
			delete(out, key)
		} else {
			out[key] = value
		}
		return out
	}
	cases := []map[string]any{valid, change("format", 2), change("build", nil), change("build", "26B 131"), change("cache_uuid", "no uuid"),
		change("source_cache_uuid", "{"+sourceUUID+"}"), change("files", map[string]any{"other": "x"}),
		change("files", map[string]any{cachefix.Stem: "ABCD"}), change("files", map[string]any{cachefix.Stem: strings.Repeat("ab", 32), "dyld_shared_cache_arm64e": strings.Repeat("ab", 32)}),
		change("rows", map[string]any{"builder": "b"}), change("rows", rowsWith(map[string]any{"builder": "b", "catalog": "b"})),
		change("rows", rowsWith(map[string]any{"builder": "b", "catalog": "c", "other": "d"})), change("space_bytes", 1000), change("space_bytes", "much"),
		change("features", "a b"), change("features", 3)}
	out := python3(t, []string{"tools/hao/src"}, `import cachebuild
from console import Stopped
answers = []
for spec in json.loads(sys.argv[1]):
    try:
        cachebuild.configuration({'cache_rebuild': spec})
        answers.append(None)
    except Stopped as error:
        answers.append([str(error), error.code])
print(json.dumps(answers))`, string(mustJSON(cases)))
	var want []any
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		_, err := ReadSpec(mustJSON(c))
		var got any
		var h *Halt
		if errors.As(err, &h) {
			got = []any{h.Text, float64(h.Code)}
		} else if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want[i]) {
			t.Errorf("%s:\n this program: %v\n the release's reader: %v", mustJSON(c), got, want[i])
		}
	}
	if s, err := ReadSpec(mustJSON(valid)); err != nil || s.UUID != familyUUID || s.Rows["guest_one"] != "g" || s.Space != 55000000000 || len(s.Files) != 2 {
		t.Fatal(s, err)
	}
	// the one rule only this reader has: the worker and every helper are named (the release's reader needs the builder)
	for _, role := range nativeRoles {
		rows := rowsWith(map[string]any{"builder": "b", "catalog": "c"})
		delete(rows, role)
		var h *Halt
		if _, err := ReadSpec(mustJSON(change("rows", rows))); !errors.As(err, &h) || h.Code != 4 || h.Text != "invalid cache rebuild asset rows" {
			t.Errorf("a spec without %s: %v", role, err)
		}
	}
}

// rowsWith is ROWS and a row for each of the native worker's roles.
func rowsWith(rows map[string]any) map[string]any {
	for _, role := range nativeRoles {
		rows[role] = "row_" + role
	}
	return rows
}

func TestCodeIdentityAgreesWithPython(t *testing.T) {
	var files []string
	for _, f := range []string{"/bin/ls", "/usr/bin/ssh", "/usr/bin/sudo", "/usr/libexec/sshd-session", "/usr/bin/codesign", "/usr/sbin/diskutil",
		"/System/Applications/Calculator.app/Contents/MacOS/Calculator", "/System/Library/CoreServices/Finder.app/Contents/MacOS/Finder",
		"/usr/libexec/airportd", "/usr/bin/python3", "/bin/sh"} {
		if h, err := os.Open(f); err == nil { // some are for root only
			h.Close()
			files = append(files, f)
		}
	}
	// a program of this test's own without a signature: the test binary may be signed or not, by the linker
	self, _ := os.Executable()
	files = append(files, self)
	if len(files) < 4 {
		t.Skip("this Mac has too few of the programs")
	}
	out := python3(t, []string{"src/host-tools/edit-engine/src"}, `import signing
answers = []
for path in sys.argv[1:]:
    try:
        answers.append(signing.code_identity(open(path, 'rb').read()))
    except Exception as error:
        answers.append('refused')
print(json.dumps(answers))`, files...)
	var want []string
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	agreed := 0
	for i, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := CodeIdentity(data)
		if err != nil {
			got = "refused"
		}
		if got != want[i] {
			t.Errorf("%s: %s (%v), the edit engine: %s", f, got, err, want[i])
		} else if got != "refused" {
			agreed++
		}
	}
	if agreed < 4 {
		t.Fatalf("only %d identities were compared", agreed)
	}
	if _, err := CodeIdentity([]byte("#!/bin/sh\n")); err == nil {
		t.Fatal("a script has a code identity")
	}
}

func TestFnmatchAgreesWithPython(t *testing.T) {
	pairs := [][2]string{{"System/Library/Extensions/AGXMetalG13X.bundle/Contents/MacOS/AGXMetalG13X", "System/Library/Extensions/AGXMetal*.bundle/Contents/MacOS/AGXMetal*"},
		{"usr/lib/libkept.dylib", "usr/lib/libkept*"}, {"usr/lib/x/libkept.dylib", "usr/*/libkept.dylib"}, {"a/b/c", "a/*"}, {"abc", "a?c"}, {"a.c", "a?c"},
		{"abc", "a[bx]c"}, {"adc", "a[!bx]c"}, {"abc", "a[!bx]c"}, {"a[c", "a[c"}, {"a+c", "a+c"}, {"aXc", "a.c"}, {"ABC", "abc"}, {"a]c", "a[]]c"}, {"", "*"}, {"x\ny", "x*y"}}
	out := python3(t, nil, "import fnmatch\nprint(json.dumps([fnmatch.fnmatchcase(n, p) for n, p in json.loads(sys.argv[1])]))", string(mustJSON(pairs)))
	var want []bool
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	for i, p := range pairs {
		if got := fnmatch(p[0], p[1]); got != want[i] {
			t.Errorf("%q against %q: %v, Python %v", p[0], p[1], got, want[i])
		}
	}
}
