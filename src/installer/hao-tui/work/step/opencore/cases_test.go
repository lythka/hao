package opencore

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// TestBindingCases runs the binding on every synthetic case of the recipe's Python tests and compares it with what
// src/kc_bind.py answered: refused or not, and when not, every file it wrote and its record. The cases are made by
// testdata/kc_bind_cases.py REPOSITORY FOLDER; HAO_OPENCORE_CASES names the folder.
func TestBindingCases(t *testing.T) {
	dir := os.Getenv("HAO_OPENCORE_CASES")
	if dir == "" {
		t.Skip("set HAO_OPENCORE_CASES to the folder testdata/kc_bind_cases.py made")
	}
	cases, err := os.ReadDir(dir)
	if err != nil || len(cases) == 0 {
		t.Fatal("no cases", err)
	}
	for _, entry := range cases {
		t.Run(entry.Name(), func(t *testing.T) {
			c := filepath.Join(dir, entry.Name())
			read := func(name string) []byte {
				b, err := os.ReadFile(filepath.Join(c, name))
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			open := func(name string) *os.Root {
				if !filepath.IsAbs(name) {
					name = filepath.Join(c, name)
				}
				r, err := os.OpenRoot(name)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close() })
				return r
			}
			var want struct {
				Returncode     int
				Stderr, Expect string
			}
			if err := json.Unmarshal(read("case.json"), &want); err != nil {
				t.Fatal(err)
			}
			bound := filepath.Join(c, "bound")
			if _, err := os.Stat(bound); err != nil {
				bound = ""
			}
			out := filepath.Join(t.TempDir(), "out")
			record, mode, err := Binding{Stage: open("stage"), Collection: read("kc"), Row: open("row"), Profile: read("profile.json"),
				Header: read("header.hpp"), RowBound: bound, Out: out, Now: func() time.Time { return time.Unix(0, 0) }}.Bind()
			if want.Returncode != 0 {
				if err == nil {
					t.Fatalf("accepted as %s what Python refused: %s", mode, want.Stderr)
				}
				if !strings.Contains(err.Error(), want.Expect) {
					t.Fatalf("refused with %q; Python said %q", err, want.Stderr)
				}
				if _, statErr := os.Stat(out); statErr == nil {
					t.Fatal("a refusal left its output folder")
				}
				t.Logf("refused alike: %v", err)
				return
			}
			if err != nil {
				t.Fatalf("refused what Python accepted: %v", err)
			}
			theirs, mine := open("out"), open(out)
			names, digests, err := filesBelow(theirs, ".")
			if err != nil {
				t.Fatal(err)
			}
			mineNames, mineDigests, err := filesBelow(mine, ".")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(names, "\n") != strings.Join(mineNames, "\n") {
				t.Fatalf("files %v, Python wrote %v", mineNames, names)
			}
			for _, name := range names {
				if digests[name] != mineDigests[name] {
					t.Errorf("%s differs from Python's", name)
				}
			}
			a, err1 := pyjson.Decode(read("record.json"))
			b, err2 := pyjson.Decode(record)
			if err1 != nil || err2 != nil {
				t.Fatal(err1, err2)
			}
			a.(*pyjson.Object).Set("date", "")
			b.(*pyjson.Object).Set("date", "")
			// with the date blanked the record is the same bytes: every value and the order of every key
			if !bytes.Equal(pyjson.Dumps(a, 2, false), pyjson.Dumps(b, 2, false)) {
				t.Errorf("the record differs from Python's:\n%s\n---\n%s", pyjson.Dumps(b, 2, false), pyjson.Dumps(a, 2, false))
			}
			t.Logf("accepted alike as %s: %d files and the record equal", mode, len(names))
		})
	}
}

// TestRecordedCases runs the binding of the recorded repairs on every call the recipe's Python tests make of
// src/repair_binding.py's bind (testdata/repair_binding_cases.py REPOSITORY FOLDER wrote them; HAO_OPENCORE_RECORDED
// names the folder, HAO_OPENCORE_RECIPE_SOURCE the recipe's folder in the repository): refused with the same words, or
// the same files and the same record but for the date and the three paths of the run.
func TestRecordedCases(t *testing.T) {
	dir, source := os.Getenv("HAO_OPENCORE_RECORDED"), os.Getenv("HAO_OPENCORE_RECIPE_SOURCE")
	if dir == "" || source == "" {
		t.Skip("set HAO_OPENCORE_RECORDED and HAO_OPENCORE_RECIPE_SOURCE")
	}
	recipe, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer recipe.Close()
	cases, err := os.ReadDir(dir)
	if err != nil || len(cases) == 0 {
		t.Fatal("no cases", err)
	}
	blank := func(record []byte) []byte {
		v, err := pyjson.Decode(record)
		if err != nil {
			t.Fatal(err)
		}
		o := v.(*pyjson.Object)
		o.Set("date", "")
		repair := o.Obj("inputs").Obj("early_vm_repair")
		repair.Set("collection_path", "").Set("capture_path", "")
		o.Obj("inputs").Obj("repair_binding").Set("reference_artifact", "")
		return pyjson.Dumps(o, 2, false)
	}
	for _, entry := range cases {
		t.Run(entry.Name(), func(t *testing.T) {
			c := filepath.Join(dir, entry.Name())
			read := func(name string) []byte {
				b, err := os.ReadFile(filepath.Join(c, name))
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			var want struct {
				Existed bool
				Refused *string
			}
			if err := json.Unmarshal(read("case.json"), &want); err != nil {
				t.Fatal(err)
			}
			artifact, err := os.OpenRoot(filepath.Join(c, "artifact"))
			if err != nil {
				t.Fatal(err)
			}
			defer artifact.Close()
			out := filepath.Join(t.TempDir(), "out")
			if want.Existed { // Python refused a folder that was there; so does this
				if err := os.Mkdir(out, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			record, err := Recorded{Recipe: recipe, Profile: read("profile.json"), Artifact: artifact, ArtifactPath: "artifact",
				Collection: read("kc"), CollectionPath: "kc", Output: out, Now: func() time.Time { return time.Unix(0, 0) }}.Bind()
			if want.Refused != nil {
				if err == nil {
					t.Fatalf("bound what Python refused: %s", *want.Refused)
				}
				words := strings.SplitN(*want.Refused, ": ", 2)[1]
				if !want.Existed && err.Error() != words {
					t.Fatalf("refused with %q; Python said %q", err, words)
				}
				if _, statErr := os.Stat(out); statErr == nil && !want.Existed {
					t.Fatal("a refusal left its output folder")
				}
				t.Logf("refused alike: %v", err)
				return
			}
			if err != nil {
				t.Fatalf("refused what Python bound: %v", err)
			}
			theirs, err := os.OpenRoot(filepath.Join(c, "out"))
			if err != nil {
				t.Fatal(err)
			}
			defer theirs.Close()
			mine, err := os.OpenRoot(out)
			if err != nil {
				t.Fatal(err)
			}
			defer mine.Close()
			names, digests, err1 := filesBelow(theirs, ".")
			mineNames, mineDigests, err2 := filesBelow(mine, ".")
			if err1 != nil || err2 != nil || strings.Join(names, "\n") != strings.Join(mineNames, "\n") {
				t.Fatalf("files %v, Python wrote %v (%v %v)", mineNames, names, err1, err2)
			}
			for _, name := range names {
				if name != "build.json" && digests[name] != mineDigests[name] {
					t.Errorf("%s differs from Python's", name)
				}
			}
			theirRecord, _ := theirs.ReadFile("build.json")
			if a, b := blank(theirRecord), blank(record); !bytes.Equal(a, b) {
				t.Errorf("the record differs from Python's:\n%s\n---\n%s", b, a)
			}
			v, _ := pyjson.Decode(record)
			t.Logf("bound alike (%s): %d files and the record equal", v.(*pyjson.Object).Obj("inputs").Obj("repair_binding").Str("binding_mode"), len(names))
		})
	}
}
