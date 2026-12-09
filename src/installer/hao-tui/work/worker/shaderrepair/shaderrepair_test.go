package shaderrepair

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// The request is the one src/workers/shader-repair/README.md documents; a worker's default is left to it.
func TestTheRequestIsTheWorkers(t *testing.T) {
	b, _ := json.Marshal(Request{Libraries: []Library{{Source: "/s/default.metallib", Path: "row/default.metallib", Profile: "hello"}}})
	if string(b) != `{"libraries":[{"source":"/s/default.metallib","path":"row/default.metallib","profile":"hello"}]}` {
		t.Error(string(b))
	}
}

func TestTheWorkerOfARelease(t *testing.T) {
	top := t.TempDir()
	for name, text := range map[string]string{
		"pipeline/release-classes.json":  `{"rows": {}}`,
		"pipeline/assemblies/a.json":     `{"golden_build": "g", "donor_build": "d"}`,
		"pipeline/inputs/golden/g/.keep": "",
		"pipeline/inputs/d/.keep":        "",
		"pipeline/inputs/common/.keep":   "",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(top, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := place.OpenTree(top, "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(tree); err == nil {
		t.Error("a tree without the row gave a worker")
	}
	row := filepath.Join(top, "pipeline/inputs/common", Row)
	if err := os.WriteFile(row, []byte(strings.Repeat("b", 64)+" store/artifacts/w/shader-repair\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tree, err = place.OpenTree(top, "a"); err != nil {
		t.Fatal(err)
	}
	w, err := New(tree)
	if err != nil || w.Path != filepath.Join(top, "store/artifacts/w/shader-repair") || w.SHA256 != strings.Repeat("b", 64) ||
		len(w.Phases) != 1 || w.Phases[0].ID != "repair" || w.Phases[0].Unit != "functions" || w.Stops == nil {
		t.Errorf("%+v %v", w, err)
	}
}

func TestTheWorkersStopsInTheAppsWords(t *testing.T) {
	s := Stops["input-differs"](map[string]string{"library": "VectorKit", "function": "f", "reason": "sync-order"})
	if s.Why != "VectorKit: sync-order in f" || s.Left == "" || len(s.Do) == 0 {
		t.Errorf("%+v", s)
	}
	if s := Stops["input-differs"](map[string]string{"library": "MPSNDArray.metallib", "reason": "source-read"}); s.Why != "MPSNDArray.metallib: source-read" {
		t.Errorf("%+v", s)
	}
	if s := Stops["worker-failed"](nil); s.What == "" || len(s.Do) == 0 {
		t.Errorf("%+v", s)
	}
}
