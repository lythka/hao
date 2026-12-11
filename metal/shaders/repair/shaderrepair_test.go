package shaderrepair

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/artifact"
)

type fakeRow struct {
	name, path, sha string
}

func (r fakeRow) Name() string                                                             { return r.name }
func (r fakeRow) Path() string                                                             { return r.path }
func (r fakeRow) SHA256() string                                                           { return r.sha }
func (r fakeRow) At(p string) artifact.RowHandle                                           { r.path = p; return r }
func (r fakeRow) Check(context.Context, func(int64)) error                                 { return nil }
func (r fakeRow) HashKnown(context.Context, string, map[string]string, func(int64)) (string, error) {
	return r.sha, nil
}
func (r fakeRow) Complete(string, string) error { return nil }

type fakeStore map[string]fakeRow

func (s fakeStore) Find(name string) (artifact.RowHandle, bool) {
	r, ok := s[name]
	return r, ok
}

// The request is the one metal/shaders/shader-repair/README.md documents; a worker's default is left to it.
func TestTheRequestIsTheWorkers(t *testing.T) {
	b, _ := json.Marshal(Request{Libraries: []Library{{Source: "/s/default.metallib", Path: "row/default.metallib", Profile: "hello"}}})
	if string(b) != `{"libraries":[{"source":"/s/default.metallib","path":"row/default.metallib","profile":"hello"}]}` {
		t.Error(string(b))
	}
}

func TestTheWorkerOfARelease(t *testing.T) {
	top := t.TempDir()
	store := fakeStore{}
	if _, err := New(store); err == nil {
		t.Error("a store without the row gave a worker")
	}
	wantPath := filepath.Join(top, "store/artifacts/w/shader-repair")
	wantSHA := strings.Repeat("b", 64)
	store[Row] = fakeRow{name: Row, path: wantPath, sha: wantSHA}
	w, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	if w.Path != wantPath || w.SHA256 != wantSHA || len(w.Phases) != 1 || len(w.Stops) != 2 {
		t.Fatalf("%+v", w)
	}
}
