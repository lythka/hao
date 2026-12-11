package compilerservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker/workertest"
	"github.com/lythka/hao/producers/edit/codesig"
)

// fixture is OCLP's payload with SERVICES copies of a made-up service (codesig's x86_64 program, whose header has no
// room for the library's command) and the row as a release places it; its build.json names the service's files, as
// CHANGE leaves them. A WHOLE row is the folder as it is.
func fixture(t *testing.T, services int, change func(map[string]string), whole bool) Config {
	t.Helper()
	top, oclp, want := t.TempDir(), t.TempDir(), t.TempDir()
	fat, err := os.ReadFile("../../edit/codesig/testdata/corpus/macho/fat-x86_64-arm64e")
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]map[string]string{"inputs": {}, "files": {service: strings.Repeat("0", 64)}}
	for _, in := range inputs {
		b := []byte(in[1])
		if in[1] == "MacOS/MTLCompilerService" {
			b = codesig.Slices(fat)[0].Data // the x86_64 program
		}
		for i := range services {
			file := filepath.Join(oclp, "payload", fmt.Sprint(i), path.Dir(path.Dir(service)), in[1])
			if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, b, 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		record["inputs"][in[0]] = work.SHA256(b)
	}
	if change != nil {
		change(record["inputs"])
	}
	b, _ := json.Marshal(record)
	for _, dir := range []string{want, filepath.Join(top, "row")} {
		if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "build.json"), b, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if !whole {
		_ = os.WriteFile(filepath.Join(want, "service"), nil, 0o644)
	}
	wantSHA, err := artifact.HashRowPath(context.Background(), want, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := artifact.MapRowStore{Row: {RowName: Row, RowPath: filepath.Join(top, "row"), RowSHA256: wantSHA}}
	return Config{Store: store, OCLP: oclp, Work: t.TempDir()}
}

func makeIt(c Config) error {
	_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	return err
}

// TestKept: a whole row is kept, and OCLP is not read.
func TestKept(t *testing.T) {
	if err := makeIt(fixture(t, 0, nil, true)); err != nil {
		t.Fatal(err)
	}
}

// TestRefused is each refusal of on-mac compiler-service and of the edit; none puts anything in the row. Making the
// service and refusing one that is not the pinned one are on the real service (TestTheRealRow).
func TestRefused(t *testing.T) {
	for want, c := range map[string]Config{
		"0 copies of the service":                 fixture(t, 0, nil, false),
		"2 copies of the service":                 fixture(t, 2, nil, false),
		"Info.plist is not the file this release": fixture(t, 1, func(f map[string]string) { f["service/Info.plist"] = "x" }, false),
		"no room for a 136-byte command":          fixture(t, 1, nil, false),
	} {
		err := makeIt(c)
		var s *work.Stop
		if !errors.As(err, &s) || !strings.Contains(s.Error()+": "+fmt.Sprint(s.Err), want) {
			t.Errorf("want %q, got %v", want, err)
		}
		row, _ := c.Store.Find(Row)
		if entries, _ := os.ReadDir(row.Path()); len(entries) != 1 {
			t.Errorf("%s: the row changed: %v", want, entries)
		}
	}
}
