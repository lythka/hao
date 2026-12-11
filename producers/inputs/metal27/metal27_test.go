package metal27

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker/workertest"
	"github.com/lythka/hao/producers/edit/codesig"
	"github.com/lythka/hao/producers/inputs/dsc"
)

// fixture is the row as a release places it, a cut that is codesig's x86_64 program (whose header has no room for the
// shim's command), and pins for that cut and its report as CHANGE leaves them. A WHOLE row is the folder as it is.
func fixture(t *testing.T, uuid string, change func(cut, report *string), whole bool) (Config, *int) {
	t.Helper()
	top, want := t.TempDir(), t.TempDir()
	fat, err := os.ReadFile("../../edit/codesig/testdata/corpus/macho/fat-x86_64-arm64e")
	if err != nil {
		t.Fatal(err)
	}
	data, r := codesig.Slices(fat)[0].Data, &dsc.Report{Image: "/Metal", Cache: dsc.CacheInfo{Directory: "/Volumes/x", UUID: uuid}}
	text, _ := (&dsc.Report{Image: "/Metal", Cache: dsc.CacheInfo{Directory: "cache", UUID: uuid}}).JSON(2)
	cut, report := work.SHA256(data), work.SHA256(text)
	if change != nil {
		change(&cut, &report)
	}
	b, _ := json.Marshal(map[string]any{"x86_64_cache": map[string]string{"uuid": "aa"},
		"metal27": map[string]any{"image": "/Metal", "cut_sha256": cut, "installed": map[string]string{report_: report, metal: "0"}}})
	for _, f := range [][2]string{{filepath.Join(top, pins), string(b)}, {filepath.Join(top, "row/root/usr/lib/libHaoMetalShim.dylib"), "ours"},
		{filepath.Join(want, "root/usr/lib/libHaoMetalShim.dylib"), "ours"}} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(f[0]), 0o755), os.WriteFile(f[0], []byte(f[1]), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if !whole {
		_ = os.WriteFile(filepath.Join(want, "Metal"), nil, 0o644)
	}
	wantSHA, err := artifact.HashRowPath(context.Background(), want, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := artifact.MapRowStore{Row: {RowName: Row, RowPath: filepath.Join(top, "row"), RowSHA256: wantSHA}}
	mounts := new(int)
	return Config{Top: top, Store: store, Rosetta: "rosetta.dmg", Work: t.TempDir(),
		mount: func(_ context.Context, _ *work.Report, _, _ string, fn func(*os.Root) error, _ ...string) error {
			*mounts++
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				return err
			}
			defer root.Close()
			return fn(root)
		}, cut: func(context.Context, string, string) (string, []byte, *dsc.Report, error) {
			if uuid != "aa" {
				return uuid, nil, nil, errors.New("Metal is not in this cache")
			}
			return uuid, data, r, nil
		}}, mounts
}

const report_ = report

func makeIt(c Config) error {
	_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	return err
}

// TestKept: a whole row is kept, and the Rosetta image is not attached.
func TestKept(t *testing.T) {
	c, mounts := fixture(t, "aa", nil, true)
	if err := makeIt(c); err != nil || *mounts != 0 {
		t.Fatal(err, *mounts)
	}
}

// TestRefused is each refusal of on-mac metal and add_reexport.py; none puts anything in the row. Signing and a Metal
// that is not the pinned one are on the real image (TestTheRealRow).
func TestRefused(t *testing.T) {
	type c = struct {
		uuid   string
		change func(cut, report *string)
	}
	for want, x := range map[string]c{
		"its shared cache is not the one":          {"bb", nil},
		"the checksum of the cut is different":     {"aa", func(cut, _ *string) { *cut = "x" }},
		"the checksum of Metal27.report.json":      {"aa", func(_, report *string) { *report = "x" }},
		"no room for a 56-byte command: the comma": {"aa", nil},
	} {
		c, _ := fixture(t, x.uuid, x.change, false)
		err := makeIt(c)
		var s *work.Stop
		if !errors.As(err, &s) || !strings.Contains(s.Error()+": "+fmt.Sprint(s.Err), want) {
			t.Errorf("want %q, got %v", want, err)
		}
		row, _ := c.Store.Find(Row)
		if entries, _ := os.ReadDir(row.Path()); len(entries) != 1 {
			t.Errorf("%s: the row changed: %v", want, entries)
		}
		if left, _ := os.ReadDir(c.Work); len(left) != 0 {
			t.Errorf("%s: left in the work folder: %v", want, left)
		}
	}
}
