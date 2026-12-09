package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The cases of patches/golden-gate-userspace/tests/test_codeid_carrier.py. Its RunTests (the linked carrier run in an
// x86_64 process beside this Mac's cache, with hao-runtime's sources) are not here: they test the carrier's code, which
// is the same bytes when the plan is the Python's.

const userspace = "../../../../../../patches/golden-gate-userspace"
const hostCache = "/System/Cryptexes/Rosetta/System/Library/dyld"

func refusal(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			u, ok := r.(Unsupported)
			if !ok {
				panic(r)
			}
			err = u
		}
	}()
	f()
	return nil
}

func TestPrologueTakesWholeInstructions(t *testing.T) {
	h := func(s string) []byte { return unhexT(t, s) }
	if n := prologue(h("554889e54157415641554154")); n != 6 {
		t.Fatal(n)
	}
	if n := prologue(h("554889e553")); n != 5 {
		t.Fatal(n)
	}
	for _, bad := range []string{"554889e5e800000000", "488d05000000004889", "55", ""} { // a call cannot move; rip-relative cannot move; too short
		if err := refusal(func() { prologue(h(bad)) }); err == nil || !strings.Contains(err.Error(), "hooked body prologue") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func unhexT(t *testing.T, s string) []byte {
	t.Helper()
	var b []byte
	for i := 0; i+1 < len(s); i += 2 {
		var c byte
		fmt.Sscanf(s[i:i+2], "%02x", &c)
		b = append(b, c)
	}
	return b
}

func clang(t *testing.T, args ...string) {
	t.Helper()
	sh(t, "clang", append([]string{"-arch", "x86_64", "-O2", "-Wall", "-Wno-deprecated-declarations"}, args...)...)
}

func TestArchiveMembers(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/a_long_member_name.c", []byte("int a(void) { return 1; }\n"), 0644)
	clang(t, "-c", dir+"/a_long_member_name.c", "-o", dir+"/a_long_member_name.o")
	sh(t, "libtool", "-static", "-o", dir+"/lib.a", dir+"/a_long_member_name.o")
	data, _ := os.ReadFile(dir + "/lib.a")
	members := readArchive(data)
	if len(members) != 1 || members[0].name != "a_long_member_name.o" || readObject(members[0].name, members[0].body).sections[0].section != "__text" {
		t.Fatalf("%+v", members)
	}
	if err := refusal(func() { readArchive([]byte("not an archive")) }); err == nil {
		t.Fatal("accepted another file as an archive")
	}
	if err := refusal(func() { readObject("x", data) }); err == nil || !strings.Contains(err.Error(), "not an x86_64 object") {
		t.Fatal(err)
	}
}

func TestObjectsMustMatchBuildJSON(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/h.c", []byte("int hao_codeid_decide(void) { return 0; }\n"), 0644)
	clang(t, "-c", dir+"/h.c", "-o", dir+"/carrier.o")
	sh(t, "libtool", "-static", "-o", dir+"/libhao_codeid.a", dir+"/carrier.o")
	sum := func(name string) string {
		b, _ := os.ReadFile(dir + "/" + name)
		return work.SHA256(b)
	}
	record, _ := json.Marshal(map[string]any{"carrier_o": sum("carrier.o"), "hao_runtime": map[string]any{"libhao_codeid_a": sum("libhao_codeid.a")}})
	os.WriteFile(dir+"/build.json", record, 0644)
	root := openRoot(t, dir)
	var n int
	if err := refusal(func() { n = len(loadObjects(root)) }); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	for _, name := range []string{"carrier.o", "libhao_codeid.a"} {
		old, _ := os.ReadFile(dir + "/" + name)
		os.WriteFile(dir+"/"+name, append(bytes.Clone(old), 0), 0644)
		if err := refusal(func() { loadObjects(root) }); err == nil || !strings.Contains(err.Error(), "its build.json records") {
			t.Fatalf("%s: %v", name, err)
		}
		os.WriteFile(dir+"/"+name, old, 0644)
	}
	os.WriteFile(dir+"/build.json", []byte("{}"), 0644)
	if err := refusal(func() { loadObjects(root) }); err == nil {
		t.Fatal("accepted objects without recorded hashes")
	}
	os.Remove(dir + "/build.json")
	if _, err := Carrier(root, root); err == nil {
		t.Fatal("planned without a cache")
	}
}

// RefusalTests: objects the carrier cannot place safely stop the link (on this Mac's own x86_64 cache).
func TestCarrierRefusals(t *testing.T) {
	if _, err := os.Stat(hostCache + "/dyld_shared_cache_x86_64"); err != nil {
		t.Skip("needs this Mac's x86_64 shared cache (Rosetta)")
	}
	dyld := openRoot(t, hostCache)
	dir := t.TempDir()
	for _, c := range []struct{ name, source, want string }{
		{"an absolute pointer needs a rebase", "int v = 1; int *const p = &v; int *get(void) { return p; }\n", "absolute pointer"},
		{"a common symbol", "int v; int get(void) { return v; }\n", "common"},
		{"an unknown symbol", "int no_such_function(void); int f(void) { return no_such_function(); }\n", "no_such_function"},
		{"the hooks must be defined", "int f(void) { return 0; }\n", "objects do not define"},
	} {
		os.WriteFile(dir+"/x.c", []byte(c.source), 0644)
		clang(t, "-c", dir+"/x.c", "-o", dir+"/x.o")
		data, _ := os.ReadFile(dir + "/x.o")
		plan, err := carrier(dyld, func() []*object { return []*object{readObject("x.o", data)} })
		var refused Unsupported
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), c.want) && !strings.Contains(err.Error(), "hao_carrier") || plan != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

const carrierDriver = `
import sys, json, hashlib
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import codeid_carrier as carrier
try:
    plan, summary = carrier.plan_cache_family(Path(sys.argv[2]), Path(sys.argv[3]))
    out = dict(files=[[p.name, [[o, hashlib.sha256(b).hexdigest(), len(b), hashlib.sha256(a).hexdigest(), len(a), r] for o, b, a, r in edits]] for p, edits in plan.items()], summary=summary)
except carrier.Unsupported as e:
    out = dict(refused=str(e))
print(json.dumps(out, indent=1))
`

func planJSON(plan *CarrierPlan, err error) string {
	var out any
	if err != nil {
		out = map[string]any{"refused": err.Error()}
	} else {
		files := []any{}
		for _, f := range plan.Files {
			edits := []any{}
			for _, e := range f.Edits {
				edits = append(edits, []any{e.Offset, work.SHA256(e.Before), len(e.Before), work.SHA256(e.After), len(e.After), e.Reason})
			}
			files = append(files, []any{f.Name, edits})
		}
		hooks := map[string]string{}
		for _, h := range plan.Hooks {
			hooks[h[0]] = h[1]
		}
		out = map[string]any{"files": files, "summary": map[string]any{"text": plan.Text, "data": plan.Data, "hooks": hooks, "stubs": plan.Stubs}}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// PlanTests, and the plan itself against the Python's: with CODEID_CACHE=FOLDER[:FOLDER] (folders holding
// dyld_shared_cache_x86_64*, read only), CODEID_ARTIFACT (the row codeid_carrier) and HAO_TEST_PYTHON.
func TestCarrierPlanPythonControl(t *testing.T) {
	caches, artifact, python := os.Getenv("CODEID_CACHE"), os.Getenv("CODEID_ARTIFACT"), os.Getenv("HAO_TEST_PYTHON")
	if caches == "" || artifact == "" || python == "" {
		t.Skip("set CODEID_CACHE, CODEID_ARTIFACT and HAO_TEST_PYTHON")
	}
	src, _ := filepath.Abs(userspace + "/src")
	for _, folder := range strings.Split(caches, ":") {
		plan, err := Carrier(openRoot(t, folder), openRoot(t, artifact))
		said, runErr := exec.Command(python, "-I", "-B", "-c", carrierDriver, src, folder, artifact).Output()
		if runErr != nil {
			t.Fatalf("%s: python: %v", folder, runErr)
		}
		var want any
		json.Unmarshal(said, &want)
		wantText, _ := json.Marshal(want)
		if got := planJSON(plan, err); got != string(wantText) {
			t.Errorf("%s: the plans differ\nGo:     %s\nPython: %s", folder, got, wantText)
			continue
		}
		if err != nil {
			t.Logf("%s: both refuse: %v", folder, err)
			continue
		}
		// test_edits
		if len(plan.Files) != 1 || plan.Files[0].Name != "dyld_shared_cache_x86_64" {
			t.Fatalf("%+v", plan.Files)
		}
		edits := plan.Files[0].Edits
		if edits[0].Reason != "code identity carrier text" || edits[1].Reason != "code identity carrier data" || !bytes.HasPrefix(edits[0].After, carrierMark) {
			t.Fatal("the text and data blobs do not lead the plan")
		}
		for _, e := range edits[2:] {
			// the jump lands inside the carrier's text (file offsets equal addresses minus one base in __TEXT)
			target := int64(e.Offset) + 5 + int64(int32(le.Uint32(e.After[1:])))
			if e.After[0] != 0xe9 || len(e.Before) != len(e.After) || target < int64(edits[0].Offset) || target >= int64(edits[0].Offset)+int64(len(edits[0].After)) {
				t.Errorf("%s: not a jump into the carrier", e.Reason)
			}
		}
		if len(plan.Hooks) != 2 || plan.Hooks[0][0] != "SecCodeCheckValidityWithErrors" || plan.Hooks[1][0] != "SecStaticCodeCheckValidityWithErrors" {
			t.Fatalf("%v", plan.Hooks)
		}
		t.Logf("%s: text %s, data %s, %d stubs, %d edits; plan sha256 %s", folder, plan.Text, plan.Data, plan.Stubs, len(edits), work.SHA256([]byte(planJSON(plan, nil))))
	}
}

func FuzzObjects(f *testing.F) {
	dir := f.TempDir()
	os.WriteFile(dir+"/x.c", []byte("extern int g(int); static int v = 3; int f(int a) { return g(a) + v; }\n"), 0644)
	if exec.Command("clang", "-arch", "x86_64", "-O2", "-c", dir+"/x.c", "-o", dir+"/x.o").Run() == nil {
		data, _ := os.ReadFile(dir + "/x.o")
		f.Add(data)
	}
	f.Add([]byte("!<arch>\n#1/20           0           0     0     100644  28        `\nname.o\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00body\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		// Whatever the bytes: an object or an archive is read, or refused; nothing reads past them.
		for _, read := range []func(){func() { readObject("x", b) }, func() { readArchive(b) }, func() { prologue(b) }} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(Unsupported); !ok {
							if _, ok := r.(interface{ RuntimeError() }); !ok {
								panic(r)
							}
						}
					}
				}()
				read()
			}()
		}
	})
}
