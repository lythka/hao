package cryptex

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

const userspaceSource = "../../../../../../patches/golden-gate-userspace/src"

func storeFolder(t *testing.T) (*Store, string) {
	t.Helper()
	folder := t.TempDir()
	put(t, filepath.Join(folder, "key.json"), `{"host_key": "x", "host_lines": ["schema golden-gate-userspace cryptex 1", "row a 00"]}`)
	s, err := OpenStore(folder, []string{"builder macOS 25G83", BuilderLine})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	return s, folder
}

// sparse writes a file of SIZE bytes with DATA at AT and nothing before it.
func sparse(t *testing.T, path string, size, at int64, data string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(data), at); err != nil {
		t.Fatal(err)
	}
}

func holes(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := holeMap(f)
	if err != nil {
		t.Fatal(err)
	}
	return len(h)
}

func TestStoreKeepsAndRestores(t *testing.T) {
	s, folder := storeFolder(t)
	work := t.TempDir()
	osWork, appWork := filepath.Join(work, "os"), filepath.Join(work, "app")
	ctx := context.Background()
	if counts, _, err := s.Restore(ctx, nil, osWork, appWork, work); err != nil || counts != nil || !strings.Contains(read(t, filepath.Join(folder, "result.json")), `"outcome": "miss"`) {
		t.Fatal(counts, err)
	}
	sparse(t, osWork, 8<<20, 6<<20, "the OS image")
	put(t, appWork, "the App image")
	counts := pyjson.New().Set("added_subtrees", int64(19)).Set("seal", "Root hash")
	app := pyjson.New().Set("image", "Fresh raw APFS container; AppOS files with hao stubs; sealed")
	if err := s.Keep(ctx, nil, osWork, appWork, counts, app); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(folder, "out", ".partial-"+s.Key)) || !exists(filepath.Join(folder, "out", s.Key, "app.dmg")) {
		t.Fatal("the entry is not complete under its key")
	}
	// the host moves a kept entry into its store and stages it for the next build
	if err := os.MkdirAll(filepath.Join(folder, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(folder, "out", s.Key), filepath.Join(folder, "in", s.Key)); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(osWork)
	os.Remove(osWork)
	os.Remove(appWork)
	got, gotApp, err := s.Restore(ctx, nil, osWork, appWork, work)
	if err != nil || got == nil || string(pyjson.Dumps(got, -1, false)) != `{"added_subtrees": 19, "seal": "Root hash"}` || !pyjson.Equal(gotApp, app) {
		t.Fatal(got, gotApp, err)
	}
	if restored, _ := os.ReadFile(osWork); !bytes.Equal(restored, original) || holes(t, osWork) != 0 || read(t, appWork) != "the App image" {
		t.Fatal("the restored images are not the stored ones, fully allocated")
	}
	if !strings.Contains(read(t, filepath.Join(folder, "result.json")), `"outcome": "hit"`) {
		t.Fatal(read(t, filepath.Join(folder, "result.json")))
	}
	// the recipe's Python reads the entry this program wrote, under the same key
	if py, err := exec.LookPath("python3"); err == nil {
		src, _ := filepath.Abs(userspaceSource)
		out, err := exec.Command(py, "-I", "-B", "-c", `import json, sys
sys.path.insert(0, sys.argv[1])
import cryptex_cache
cache = cryptex_cache.Cache(sys.argv[2], guest=["builder macOS 25G83", sys.argv[4]])
print(cache.key, json.dumps(cache.restore(sys.argv[3] + "/py-os", sys.argv[3] + "/py-app", sys.argv[3])))`, src, folder, work, BuilderLine).CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "cryptex cache: hit "+s.Key) || !strings.Contains(string(out), s.Key+` [{"added_subtrees": 19, "seal": "Root hash"}, {"image": `) {
			t.Fatalf("the Python module on this program's entry: %v %s", err, out)
		}
		if a, _ := os.ReadFile(filepath.Join(work, "py-os")); !bytes.Equal(a, original) {
			t.Fatal("the Python module restored other bytes")
		}
	}
	// a stored image that is not the recorded one: nothing is left, the outcome says so, and the images are built
	os.Remove(osWork)
	os.Remove(appWork)
	if err := os.WriteFile(filepath.Join(folder, "in", s.Key, "app.dmg"), []byte("the App image?"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.Restore(ctx, nil, osWork, appWork, work); err != nil || got != nil || exists(osWork) || exists(appWork) ||
		!strings.Contains(read(t, filepath.Join(folder, "result.json")), `"outcome": "corrupt"`) {
		t.Fatal(got, err)
	}
	// an entry of other key lines under this key is not taken
	entry := read(t, filepath.Join(folder, "in", s.Key, "entry.json"))
	os.WriteFile(filepath.Join(folder, "in", s.Key, "entry.json"), []byte(strings.Replace(entry, "row a 00", "row a 01", 1)), 0o644)
	if got, _, err := s.Restore(ctx, nil, osWork, appWork, work); err != nil || got != nil || !strings.Contains(read(t, filepath.Join(folder, "result.json")), "entry does not match the key lines") {
		t.Fatal(got, err)
	}
}

func TestStoreKeepsApplesAppImageByName(t *testing.T) {
	s, folder := storeFolder(t)
	work := t.TempDir()
	put(t, filepath.Join(work, "os"), "os")
	put(t, filepath.Join(work, "app.dmg"), "Apple's own")
	app := pyjson.New().Set("image", appleApp)
	if err := s.Keep(context.Background(), nil, filepath.Join(work, "os"), filepath.Join(work, "app.dmg"), pyjson.New(), app); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(folder, "out", s.Key, "app.dmg")) { // Apple's image is not stored: it comes from the row again
		t.Fatal("Apple's App image was stored")
	}
	os.MkdirAll(filepath.Join(folder, "in"), 0o755)
	os.Rename(filepath.Join(folder, "out", s.Key), filepath.Join(folder, "in", s.Key))
	if got, _, err := s.Restore(context.Background(), nil, filepath.Join(work, "os2"), filepath.Join(work, "app2"), work); err != nil || got == nil || read(t, filepath.Join(work, "app2")) != "Apple's own" {
		t.Fatal(got, err)
	}
}

func TestAllocateFillsEveryHole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image")
	sparse(t, path, 8<<20, 6<<20, "data")
	before, _ := os.ReadFile(path)
	if holes(t, path) == 0 {
		t.Skip("this file system reports no holes")
	}
	filled, err := Allocate(context.Background(), nil, path)
	after, _ := os.ReadFile(path)
	if err != nil || filled < 6<<20 || holes(t, path) != 0 || !bytes.Equal(before, after) {
		t.Fatal(filled, err)
	}
	if again, err := Allocate(context.Background(), nil, path); err != nil || again != 0 {
		t.Fatal(again, err)
	}
}

func TestTargetLines(t *testing.T) {
	lines, err := TargetLines(cachefix.Target{Model: "MacBookPro9,2", Data: []byte(`{"model_gates": {"renamed": "NacBookPro9,2", "note": "n"}, "other": 1}`)})
	if err != nil || lines[0] != "target model MacBookPro9,2" || len(lines[1]) != len("target model_gates ")+64 {
		t.Fatal(lines, err)
	}
	if py, err := exec.LookPath("python3"); err == nil {
		data := filepath.Join(t.TempDir(), "target.json")
		put(t, data, `{"model_gates": {"renamed": "NacBookPro9,2", "note": "n"}, "other": 1}`)
		src, _ := filepath.Abs(userspaceSource)
		cmd := exec.Command(py, "-I", "-B", "-c", "import sys\nsys.path.insert(0, sys.argv[1])\nimport cryptex_cache\nprint('\\n'.join(cryptex_cache.target_lines()))", src)
		cmd.Env = append(os.Environ(), "HAO_TARGET_MODEL=MacBookPro9,2", "HAO_TARGET_DATA="+data)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != strings.Join(lines, "\n") {
			t.Fatalf("the Python module's lines: %s (%v), this program's: %v", out, err, lines)
		}
	}
	if lines, _ := TargetLines(cachefix.Target{}); lines[0] != "target model none" || lines[1] != "target model_gates none" {
		t.Fatal(lines)
	}
}
