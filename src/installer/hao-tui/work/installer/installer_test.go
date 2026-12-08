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

// answer is chosen.py's, for a release of two downloads and an archive with one part.
func answer(t *testing.T) []byte {
	b, err := json.Marshal(map[string]any{"assembly": "/hao/a.json", "target": "/hao/t.json", "set": "/hao/s.json", "skip_optional": []string{"caches"},
		"record": map[string]any{"model": "MacBookPro9,2", "target": "mbp92", "assembly": "a", "golden_build": "26B131", "donor_build": "25G342",
			"hao_commit": "c0ffee", "unproven": []string{"not tried"}, "profile": nil},
		"release": map[string]any{"version": "v9.9.9", "assembly": "a", "golden_build": "26B131",
			"downloads": []any{map[string]any{"row": "python_arm64", "name": "py", "url": "https://x/py", "size": 10, "sha256": sumA},
				map[string]any{"row": "python_x86_64", "name": "py86", "url": "https://x/py86", "size": 20, "sha256": sumB}},
			"assets": []any{map[string]any{"row": "part", "file": "part", "url": "https://x/all.tar", "size": 5, "sha256": sumC, "bundle": "all.tar"}},
			"bundle": map[string]any{"file": "all.tar", "url": "https://x/all.tar", "size": 100, "sha256": sumD, "members": []string{"part"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hao(t *testing.T, reply []byte, fails error) (Hao, *[]string) {
	top := filepath.Join(t.TempDir(), "kit")
	if err := os.MkdirAll(filepath.Join(top, "store"), 0o755); err != nil {
		t.Fatal(err)
	}
	var ran []string
	h := Hao{Top: top, Signed: &trust.Release{Path: "/private/release.json"}, Python: "/py", Fetch: fetch.Options{Cache: filepath.Join(top, "cache")}}
	h.Host = host(func(argv []string) ([]byte, error) { ran = argv; return reply, fails })
	return h, &ran
}

type host func([]string) ([]byte, error)

func (h host) Run(_ context.Context, argv ...string) ([]byte, error) { return h(argv) }

func TestAnOrder(t *testing.T) {
	h, ran := hao(t, answer(t), nil)
	o, err := h.Order(t.Context(), engine.Choice{Kind: "other", Model: "MacBookPro9,2"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/py", "-I", "-B", filepath.Join(h.Top, "tools/hao/src/chosen.py"), "/private/release.json", "other", "MacBookPro9,2"}; !slices.Equal(*ran, want) {
		t.Errorf("ran %q", *ran)
	}
	if o.Model() != "MacBookPro9,2" || len(o.Unproven()) != 1 || o.record.HaoCommit != "c0ffee" || o.mac != "/hao/t.json" || o.recipes != "/hao/s.json" || !slices.Equal(o.skip, []string{"caches"}) {
		t.Errorf("%+v %+v", o, o.record)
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
	h, _ := hao(t, answer(t), nil)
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
	h, _ := hao(t, []byte("@hao {\"ev\": \"stop\", \"what\": \"iMac4,1 is not supported\", \"why\": \"its CPU\", \"options\": []}\n"), errors.New("exit status 1"))
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "other", Model: "iMac4,1"}); !errors.As(err, &s) || s.What != "iMac4,1 is not supported" || s.Why != "its CPU" {
		t.Errorf("%v", err)
	}
	h, _ = hao(t, nil, errors.New("Traceback"))
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "detect"}); !errors.As(err, &s) || s.Left != untouched || !strings.Contains(s.Why, "Traceback") {
		t.Errorf("%v", err)
	}
	h, _ = hao(t, []byte("{}"), nil)
	if _, err := h.Order(t.Context(), engine.Choice{Kind: "detect"}); !errors.As(err, &s) {
		t.Errorf("an answer without anything in it: %v", err)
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
