package installer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/program"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/trust"
)

const (
	sumA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sumB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sumC = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	sumD = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

// release is a release of two downloads and an archive with one part, which builds the proven Mac's image.
func release(t *testing.T, dir string) string {
	b, err := json.Marshal(map[string]any{"version": "v9.9.9", "assembly": "mbp92-26B131-beta-v0.0.1", "golden_build": "26B131",
		"hao_patcher": "c0ffee", "proven_models": []string{"MacBookPro9,2"}, "installer": map[string]any{"patch_set": "recovery"},
		"downloads": []any{map[string]any{"row": "python_arm64", "name": "py", "url": "https://x/py", "size": 10, "sha256": sumA},
			map[string]any{"row": "python_x86_64", "name": "py86", "url": "https://x/py86", "size": 20, "sha256": sumB}},
		"assets": []any{map[string]any{"row": "part", "file": "part", "url": "https://x/all.tar", "size": 5, "sha256": sumC, "bundle": "all.tar"}},
		"bundle": map[string]any{"file": "all.tar", "url": "https://x/all.tar", "size": 100, "sha256": sumD, "members": []string{"part"}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "release.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// hao is a kit with what says which Mac needs what, copied from the tree this package is in, and a host that runs nothing
// but macOS's ls (it reads the folders' access lists): no Python is started to find out what a Mac needs.
func hao(t *testing.T) (Hao, *[][]string) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(dir, "kit")
	if err := os.MkdirAll(filepath.Join(top, "store"), 0o755); err != nil {
		t.Fatal(err)
	}
	const tree = "../../../../.."
	for _, pattern := range []string{"packs/*.json", "pipeline/order.txt", "pipeline/targets/*.json", "pipeline/profiles/*.json",
		"pipeline/assemblies/*.json", "src/host-tools/oclp-hardware/models.json", "src/host-tools/oclp-hardware/profiles/*.json",
		"tools/hao/data/detect-rules.json", "patches/*/patch.json"} {
		found, _ := filepath.Glob(filepath.Join(tree, pattern))
		for _, f := range found {
			rel, _ := filepath.Rel(tree, f)
			data, err := os.ReadFile(f)
			if err = errors.Join(err, os.MkdirAll(filepath.Dir(filepath.Join(top, rel)), 0o755), os.WriteFile(filepath.Join(top, rel), data, 0o644)); err != nil {
				t.Fatal(err)
			}
		}
	}
	var ran [][]string
	h := Hao{Top: top, Signed: &trust.Release{Path: release(t, dir)}, Python: "/py", Fetch: fetch.Options{Cache: filepath.Join(top, "cache")}}
	h.Host = host(func(ctx context.Context, argv []string) ([]byte, error) {
		if argv[0] == "/bin/ls" {
			return engine.System{}.Run(ctx, argv...)
		}
		ran = append(ran, argv)
		return nil, errors.New("exit status 1")
	})
	return h, &ran
}

type host func(context.Context, []string) ([]byte, error)

func (h host) Run(ctx context.Context, argv ...string) ([]byte, error) { return h(ctx, argv) }

func TestAnOrder(t *testing.T) {
	h, ran := hao(t)
	o, err := h.Order(t.Context(), engine.Choice{Kind: "other", Model: "MacBookPro10,2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 0 {
		t.Errorf("ran %q", *ran)
	}
	composed := filepath.Join(h.Top, "pipeline/composed/macbookpro10-2")
	if o.Model() != "MacBookPro10,2" || len(o.Unproven()) != 1 || o.record.HaoCommit != "c0ffee" || o.record.Target != "macbookpro10-2" ||
		o.mac != filepath.Join(composed, "targets/macbookpro10-2.json") || o.recipes != filepath.Join(composed, "profiles/macbookpro10-2.json") ||
		o.assembly != filepath.Join(composed, "assemblies/macbookpro10-2-26B131.json") || len(o.skip) != 0 {
		t.Errorf("%+v", o.record)
	}
	for _, f := range []string{o.mac, o.recipes, o.assembly} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("the composed Mac's file is not there: %v", err)
		}
	}
	if c := o.Chosen(); c.Composed == nil || c.Composed.Overlay != "mbp92" || c.Mac.Model != "MacBookPro10,2" {
		t.Errorf("what was found out about the Mac: %+v", c.Record)
	}
	if !o.Release.SigFile {
		t.Error("a signed release is shown as unsigned")
	}
	if files, bytes := o.Missing(); files != 3 || bytes != 130 {
		t.Errorf("%d files, %d bytes to download", files, bytes)
	}
	var gets int
	for _, s := range o.Plan().Steps {
		if s.ID.IsDownload() {
			gets++
		}
	}
	if gets != 3 {
		t.Errorf("%d downloads in the plan", gets)
	}
}

// A file that is here at its size is not downloaded again; the archive only when something in it is missing.
func TestWhatIsHereIsNotMissing(t *testing.T) {
	h, _ := hao(t)
	put := func(sum string, size int) {
		p := fetch.Path(h.Fetch.Cache, sum)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, make([]byte, size), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		sum    string
		size   int
		files  int
		missed int64
	}{{sumA, 10, 2, 120}, {sumB, 19, 2, 120}, {sumC, 5, 1, 20}} {
		put(c.sum, c.size)
		o, err := h.Order(t.Context(), engine.Choice{Kind: "model", Model: "MacBookPro9,2"})
		if err != nil {
			t.Fatal(err)
		}
		if files, bytes := o.Missing(); files != c.files || bytes != c.missed {
			t.Errorf("with %.4s: %d files, %d bytes; want %d, %d", c.sum, files, bytes, c.files, c.missed)
		}
	}
}

func TestAnOrderThatIsRefused(t *testing.T) {
	var s *work.Stop
	h, ran := hao(t)
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "other", Model: "iMac4,1"}); !errors.As(err, &s) || !strings.HasPrefix(s.What, "iMac4,1 is not supported") || !strings.Contains(s.Why, "lacks ssse3") {
		t.Errorf("%v", err)
	}
	// this Mac does not answer: a Stop that says so, and what was asked
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "detect"}); !errors.As(err, &s) || s.What != "this Mac could not be read" || s.Left == "" || len(s.Do) == 0 ||
		len(*ran) != 1 || !slices.Equal((*ran)[0], []string{"sysctl", "-n", "hw.model"}) {
		t.Errorf("%v, after %q", err, *ran)
	}
	if _, err := os.Stat(filepath.Join(h.Top, "pipeline/composed")); err == nil {
		t.Error("a refusal left files behind")
	}
	// a release that is not one
	if err := os.WriteFile(h.Signed.Path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "model", Model: "MacBookPro9,2"}); !errors.As(err, &s) {
		t.Errorf("a release without anything in it: %v", err)
	}
	// A developer's checkout whose store is the shared one: the job would put links in it.
	if err := errors.Join(os.Remove(filepath.Join(h.Top, "store")), os.Symlink("/somewhere/else", filepath.Join(h.Top, "store"))); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "detect"}); !errors.As(err, &s) || !strings.Contains(s.Why, "/somewhere/else") {
		t.Errorf("a shared store: %v", err)
	}
}

// What a tool of hao says about the drive is corrected: it does not know that the drive was erased before it ran.
func TestAFailureAfterTheErase(t *testing.T) {
	var s *work.Stop
	err := failed(t.Context(), "x", &work.Stop{What: "the Recovery could not be read", Left: "the USB drive was not touched"})
	if !errors.As(err, &s) || s.Left != erased || len(s.Do) == 0 {
		t.Errorf("%+v", s)
	}
	err = failed(t.Context(), "the kit", &program.Failed{Program: "golden-run", Line: "no space left", Err: errors.New("exit status 1")})
	if !errors.As(err, &s) || s.What != "the kit" || s.Why != "no space left" || s.Left != erased {
		t.Errorf("%+v", s)
	}
	ctx, stop := context.WithCancelCause(t.Context())
	stop(work.ErrStopped)
	if err := failed(ctx, "x", errors.New("killed")); !errors.Is(err, work.ErrStopped) {
		t.Errorf("a stopped job: %v", err)
	}
}

func TestRemoveAllTakesReadOnlyFolders(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work")
	in := filepath.Join(dir, "a", "b")
	if err := errors.Join(os.MkdirAll(in, 0o755), os.WriteFile(filepath.Join(in, "f"), nil, 0o400), os.Chmod(in, 0o500), os.Chmod(filepath.Dir(in), 0o500)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(detach(t.Context(), dir), removeAll(dir)); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(dir); err == nil {
		t.Error("it is still there")
	}
}
