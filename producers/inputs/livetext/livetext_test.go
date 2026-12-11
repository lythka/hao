package livetext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker/workertest"
)

var mil = "program\n    " + rewrites[0][0] + " {\n        " + rewrites[1][0] + "\n    }\n"

// fixture is a made-up System in SYS and the row as a release places it in TOP, whose pin is the row made from that
// System, its library repaired to "repaired". CHANGE alters the System afterwards.
func fixture(t *testing.T, change func(sys string)) (Config, string, *int) {
	t.Helper()
	top, sys := t.TempDir(), t.TempDir()
	put := func(file, text string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	system := map[string]string{library: "apple library", detector + "/model.mil": mil, detector + "/weights/weight.bin": "w",
		detector + "/analytics/coremldata.bin": "a"}
	made := map[string]string{"MPSNDArray.metallib": "repaired", "detector/model.mil": strings.NewReplacer(rewrites[0][0], rewrites[0][1],
		rewrites[1][0], rewrites[1][1]).Replace(mil), "detector/weights/weight.bin": "w", "detector/analytics/coremldata.bin": "a"}
	record := map[string]any{"files": map[string]string{"LiveText.dylib": work.SHA256([]byte("ours"))},
		"inputs": map[string]any{"MPSNDArray.metallib": map[string]string{"source_sha256": work.SHA256([]byte(system[library]))}}}
	for rel, text := range made {
		record["files"].(map[string]string)[rel] = work.SHA256([]byte(text))
	}
	b, _ := json.Marshal(record)
	whole := filepath.Join(t.TempDir(), "whole")
	for _, dir := range []string{whole, filepath.Join(top, "row")} {
		put(filepath.Join(dir, "runtime/build.json"), string(b), 0o644)
		put(filepath.Join(dir, "runtime/LiveText.dylib"), "ours", 0o755)
	}
	for rel, text := range made {
		put(filepath.Join(whole, "runtime", rel), text, 0o644)
	}
	for rel, text := range system {
		put(filepath.Join(sys, rel), text, 0o644)
	}
	if change != nil {
		change(sys)
	}
	wantSHA, err := artifact.HashRowPath(context.Background(), whole, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := artifact.MapRowStore{Row: {RowName: Row, RowPath: filepath.Join(top, "row"), RowSHA256: wantSHA}}
	mounts := new(int)
	c := Config{Store: store, System: "filesystem.dmg",
		Work: t.TempDir(), mount: func(_ context.Context, _ *work.Report, _, image string, fn func(*os.Root) error, _ ...string) error {
			*mounts++
			root, err := os.OpenRoot(sys)
			if err != nil {
				return err
			}
			defer root.Close()
			return fn(root)
		}, repair: func(_ context.Context, _ *work.Report, source, out, want string) error {
			if source != filepath.Join(sys, library) {
				return errors.New("not the System's library: " + source)
			}
			if err := os.WriteFile(filepath.Join(out, "MPSNDArray.metallib"), []byte("repaired"), 0o600); err != nil || want != work.SHA256([]byte("repaired")) {
				return errors.Join(err, errors.New("what was made is not what this release expects"))
			}
			return nil
		}}
	return c, filepath.Join(top, "row"), mounts
}

func makeIt(c Config) error {
	_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	return err
}

func files(t *testing.T, dir string) (out []string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		out = append(out, strings.TrimPrefix(p, dir))
		return err
	})
	return out
}

// TestMade: both parts take their place and the row is whole; a second run keeps it without opening the System.
func TestMade(t *testing.T) {
	c, row, mounts := fixture(t, nil)
	if err := makeIt(c); err != nil {
		t.Fatal(err)
	}
	r, _ := c.Store.Find(Row)
	if err := r.Check(context.Background(), nil); err != nil {
		t.Fatal(err, files(t, row))
	}
	if left := files(t, c.Work); len(left) != 1 {
		t.Errorf("left in the work folder: %v", left)
	}
	if err := makeIt(c); err != nil || *mounts != 1 {
		t.Errorf("the whole row was made again: %v, %d mounts", err, *mounts)
	}
}

// TestRefused is each refusal of on-mac runtime and detector.prepare; none puts anything in the row.
func TestRefused(t *testing.T) {
	write := func(rel, text string) func(string) {
		return func(sys string) { _ = os.WriteFile(filepath.Join(sys, detector, rel), []byte(text), 0o644) }
	}
	for want, change := range map[string]func(string){
		"its MPSNDArray library is not the one": func(sys string) { _ = os.WriteFile(filepath.Join(sys, library), []byte("another"), 0o644) },
		`has 0 of "pixel_buffer`:                write("model.mil", "program\n"),
		`has 2 of "pixel_buffer`:                write("model.mil", mil+mil),
		"the text detector is different":        write("weights/weight.bin", "x"),
		"a link in the text detector: more":     func(sys string) { _ = os.Symlink("weights", filepath.Join(sys, detector, "more")) },
	} {
		c, row, _ := fixture(t, change)
		before := files(t, row)
		err := makeIt(c)
		var s *work.Stop
		if !errors.As(err, &s) || !strings.Contains(s.Error()+": "+fmt.Sprint(s.Err), want) {
			t.Errorf("want %q, got %v (%v)", want, err, s.Err)
		}
		if after := files(t, row); !slices.Equal(before, after) {
			t.Errorf("%s: the row changed: %v", want, after)
		}
	}
	c, row, _ := fixture(t, nil)
	repair := c.repair
	c.repair = func(ctx context.Context, rep *work.Report, source, out, _ string) error {
		return repair(ctx, rep, source, out, "another")
	}
	if err := makeIt(c); err == nil || len(files(t, row)) != 4 {
		t.Errorf("a repair that is not the pinned one: %v %v", err, files(t, row))
	}
}

// TestStopped: a job stopped while the library is repaired ends with the stop, and leaves nothing in the row or the
// work folder.
func TestStopped(t *testing.T) {
	c, row, _ := fixture(t, nil)
	ctx, stop := context.WithCancel(context.Background())
	c.repair = func(ctx context.Context, _ *work.Report, _, out, _ string) error {
		_ = os.WriteFile(filepath.Join(out, "MPSNDArray.metallib"), []byte("half"), 0o600)
		stop()
		<-ctx.Done()
		return context.Cause(ctx)
	}
	_, err := workertest.Step(ctx, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	if !errors.Is(err, context.Canceled) && !errors.Is(err, work.ErrStopped) {
		t.Errorf("not the stop: %v", err)
	}
	if left := files(t, c.Work); len(left) != 1 || len(files(t, row)) != 4 {
		t.Errorf("left behind: %v, row %v", left, files(t, row))
	}
}
