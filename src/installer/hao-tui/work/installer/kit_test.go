package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/root"
)

func sourceKitForTest(t *testing.T, j *job) {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	meta := "{\"commit\":\"kitfixture\",\"dirty\":false}"
	if err := w.WriteHeader(&tar.Header{Name: ".hao-source", Mode: 0644, Size: int64(len(meta))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(meta)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))
	j.record.HaoCommit = "kitfixture"
	j.Fetch.Cache = t.TempDir()
	p := fetch.Path(j.Fetch.Cache, digest)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	j.set = &fetch.Set{SourceKit: &fetch.File{SHA256: digest, Size: int64(b.Len())}}
}

// Each path stops at its first missing input, before expanding or mounting an
// image. This exercises the stage invoked by Order.Make on an installer job.
func TestKitStageChoosesReleaseImplementation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		record, source bool
		want           string
	}{
		{"old release", false, true, "no checksum for kdk"},
		{"native release without source pin", true, false, "missing source kit pin"},
		{"native release", true, true, "missing-assembly.json"},
		{"composed target", true, true, "no checksum for kdk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "pipeline")
			if err := os.Mkdir(p, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p, "release-classes.json"), []byte(`{"rows":{}}`), 0644); err != nil {
				t.Fatal(err)
			}
			tree, err := place.NewTree(dir)
			if err != nil {
				t.Fatal(err)
			}
			j := job{dir: dir, tree: tree, Order: &Order{Hao: Hao{Top: dir}, Release: &engine.Release{}, assembly: filepath.Join(dir, "missing-assembly.json")}}
			if tc.name == "composed target" {
				j.record.Assembly = j.assembly
			}
			if tc.record {
				j.Release.Assets = []engine.Asset{{Row: "efi_record"}}
			}
			if tc.source {
				sourceKitForTest(t, &j)
			}
			plan := work.Plan{Layers: []work.Layer{{ID: "kit"}}, Steps: []work.Step{{ID: work.StepKit, Layer: "kit"}}}
			task := work.Begin(t.Context(), plan, func(r *work.Run) error { return r.Step(work.StepKit, j.kit) })
			for range task.Events() {
			}
			err = task.Wait()
			var stop *work.Stop
			if !errors.As(err, &stop) || !strings.Contains(stop.Why+" "+stop.Err.Error(), tc.want) {
				t.Fatalf("staging: %v (%+v)", err, stop)
			}
			if _, err := os.Stat(j.share()); !os.IsNotExist(err) {
				t.Fatal("left a finished kit", err)
			}
		})
	}
}

// A distributed source tree can omit source-only files used when the release
// was cut. The kit must retain that release's authenticated recipe identity.
func TestNativeKitUsesReleaseRecipeDigest(t *testing.T) {
	digest := engine.Ref(strings.Repeat("0123456789abcdef", 4))
	j := job{Order: &Order{Release: &engine.Release{
		Assets:  []engine.Asset{{Row: "efi_record"}},
		Recipes: map[string]engine.Ref{"hao-command": digest},
	}}}
	config, ok := j.goKit()
	if !ok || config.Digests["hao-command"] != string(digest) {
		t.Fatalf("release recipe digest missing from native staging: %v", config.Digests)
	}
}

type stopBeforeDisk struct {
	work.Privileged
	reached bool
}

func (s *stopBeforeDisk) Erase(context.Context, work.Target, int) (work.Volumes, error) {
	s.reached = true
	return work.Volumes{}, errors.New("all loose files were verified")
}

func TestMakePlansLooseAssetsBeforeTheDrive(t *testing.T) {
	dir := t.TempDir()
	source := []byte("fixture")
	digest := fmt.Sprintf("%x", sha256.Sum256(source))
	cache := filepath.Join(dir, "cache")
	p := fetch.Path(cache, digest)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, source, 0644); err != nil {
		t.Fatal(err)
	}
	item := func(name, row string) map[string]any {
		return map[string]any{"name": name, "file": name, "row": row, "size": len(source), "sha256": digest, "url": "https://example.invalid/" + name}
	}
	row := map[string]string{"arm64": "python_arm64", "amd64": "python_x86_64"}[runtime.GOARCH]
	data, err := json.Marshal(map[string]any{"downloads": []any{item("python", row)}, "assets": []any{item("efi.json", "efi_record"), item("COPYING", "efi_record_license")}, "bootstrap": map[string]any{"kit": item("source.tgz", "hao_builder_kit")}})
	if err != nil {
		t.Fatal(err)
	}
	var release engine.Release
	if err := json.Unmarshal(data, &release); err != nil {
		t.Fatal(err)
	}
	set, err := fetch.Read(data, "")
	if err != nil {
		t.Fatal(err)
	}
	mock := &stopBeforeDisk{}
	o := Order{Hao: Hao{Top: dir, Fetch: fetch.Options{Cache: cache, Strict: true}}, Release: &release, set: set,
		admin: func(*work.Run, string, root.Files) (work.Privileged, error) { return mock, nil }}
	task := work.Begin(t.Context(), o.Plan(), o.Make(work.Target{}))
	for range task.Events() {
	}
	err = task.Wait()
	if !mock.reached || err == nil || !strings.Contains(err.Error(), "all loose files were verified") {
		t.Fatalf("did not reach the stub after verification: %v", err)
	}
}
