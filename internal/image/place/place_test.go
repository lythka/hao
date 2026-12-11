package place

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

const checkout = "../../.."

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func nothing(int64) {}

func write(t *testing.T, path string, b []byte, mode fs.FileMode) string {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, b, 0o600), os.Chmod(path, mode)); err != nil {
		t.Fatal(err)
	}
	return path
}

// hao is a small hao tree, a cache and a release.
type hao struct {
	t          *testing.T
	top, cache string
	classes    map[string]any
	release    map[string]any
	stopped    bool // the job's context has ended already
}

func newHao(t *testing.T) *hao {
	d := t.TempDir()
	h := &hao{t: t, top: filepath.Join(d, "hao"), cache: filepath.Join(d, "cache"), classes: map[string]any{},
		release: map[string]any{"assembly": "test", "downloads": []any{}, "assets": []any{}}}
	write(t, filepath.Join(h.top, "release/assemblies/test.json"), []byte(`{"golden_build": "27A1", "donor_build": "26A1"}`), 0o644)
	for _, l := range []string{"golden/27A1", "26A1", "common"} {
		if err := os.MkdirAll(filepath.Join(h.top, "release/inputs", l), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(h.cache, "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *hao) store(name string) string { return filepath.Join(h.top, "store", name) }

func (h *hao) row(lock, name, text string) {
	write(h.t, filepath.Join(h.top, "release/inputs", lock, name), []byte(text), 0o644)
}

// file puts B in the cache and in the release's LIST as row ROW.
func (h *hao) file(list, row string, b []byte, more map[string]any) string {
	e := map[string]any{"row": row, "size": len(b), "sha256": digest(b)}
	for k, v := range more {
		e[k] = v
	}
	h.release[list] = append(h.release[list].([]any), e)
	return write(h.t, filepath.Join(h.cache, "sha256", digest(b)), b, 0o644)
}

// place runs All as a job.
func (h *hao) place() (out *Result, err error) {
	h.t.Helper()
	release, _ := json.Marshal(h.release)
	classes, _ := json.Marshal(map[string]any{"rows": h.classes})
	write(h.t, filepath.Join(h.top, "release/release-classes.json"), classes, 0o644)
	j := jobs.Begin(context.Background(), work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: jobs.StepPlace, Layer: "l"}}},
		func(run *jobs.Run) error {
			return run.Step(jobs.StepPlace, func(ctx context.Context, rep *work.Report) error {
				rep.Phases(2)
				if h.stopped {
					stopped, cancel := context.WithCancelCause(ctx)
					cancel(work.ErrStopped)
					ctx = stopped
				}
				var err error
				out, err = All(ctx, rep, h.top, release, h.cache)
				return err
			})
		})
	err = j.Wait()
	_ = filepath.WalkDir(filepath.Join(h.top, "store"), func(p string, _ fs.DirEntry, _ error) error {
		if strings.HasPrefix(filepath.Base(p), ".place-") {
			h.t.Errorf("a staging folder is left: %s", p)
		}
		return nil
	})
	return out, err
}

func (h *hao) refused(says string) {
	h.t.Helper()
	_, err := h.place()
	var s *work.Stop
	if !errors.As(err, &s) || !strings.Contains(errors.Join(s.Err, s).Error(), says) || s.Left == "" || len(s.Do) == 0 {
		h.t.Errorf("want %q in %v", says, err)
	}
}

type member struct {
	name, body, link string
	kind             byte
	mode             int64
}

func archive(t *testing.T, zip bool, members ...member) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, m := range members {
		if m.kind == 0 {
			m.kind = tar.TypeReg
		}
		if m.mode == 0 {
			m.mode = 0o644
		}
		if err := w.WriteHeader(&tar.Header{Typeflag: m.kind, Name: m.name, Linkname: m.link, Size: int64(len(m.body)), Mode: m.mode,
			ModTime: time.Unix(1e9, 0)}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(m.body))
	}
	_ = w.Close()
	if !zip {
		return b.Bytes()
	}
	var z bytes.Buffer
	g := gzip.NewWriter(&z)
	_, _ = g.Write(b.Bytes())
	_ = g.Close()
	return z.Bytes()
}

func hashOf(t *testing.T, path string) string {
	t.Helper()
	got, err := Row{}.hashRow(t.Context(), path, nothing)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// folderRow is the row sha256 of a folder with FILES (0644).
func folderRow(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	for name, b := range files {
		write(t, filepath.Join(d, name), []byte(b), 0o644)
	}
	return hashOf(t, d)
}

func TestFilesAndArchivesArePlaced(t *testing.T) {
	h := newHao(t)
	blob, lib := []byte("pinned file"), append([]byte{0xcf, 0xfa, 0xed, 0xfe}, "library"...)
	tree := archive(t, false, member{name: "./ok.txt", body: "ok"}, member{name: "sub/", kind: tar.TypeDir, mode: 0o700})
	runtime := archive(t, true, member{name: "top/GENERATE.md", body: "g"}, member{name: "top/payload/bin/hao", body: "h"})
	h.file("downloads", "blob", blob, nil)
	h.file("assets", "lib", lib, nil)
	h.file("assets", "shim", tree, map[string]any{"format": "tar"})
	h.file("assets", "runtime", runtime, map[string]any{"format": "file"})
	h.file("assets", "hao_bootstrap", []byte("x"), map[string]any{"role": "bootstrap"})
	h.file("assets", "kit", []byte("y"), map[string]any{"role": "builder-kit"})
	h.release["made_on_mac"] = []any{map[string]any{"row": "kernel"}, map[string]any{"row": "blob"}}
	h.release["harvested"] = []any{"icons", map[string]any{"row": "fonts"}}
	h.classes["runtime"] = map[string]any{"unpack": map[string]any{"strip": 1, "into": "parent"}, "source_sha256": digest(runtime)}
	h.row("golden/27A1", "blob", "# a note\n"+digest(blob)+" store/in/blob   # another\n")
	h.row("common", "blob", "- store/never\n") // the first folder that has a row wins
	h.row("26A1", "lib", digest(lib)+" store/lib/x.dylib\n")
	want := t.TempDir()
	write(t, filepath.Join(want, "ok.txt"), []byte("ok"), 0o644)
	if err := os.Mkdir(filepath.Join(want, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.row("common", "shim", hashOf(t, want)+" store/shim\n")
	h.row("common", "runtime", folderRow(t, map[string]string{"bin/hao": "h"})+" store/rt/payload\n")
	out, err := h.place()
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(*out); got != "{[blob lib shim runtime] [] [] [kernel icons fonts]}" {
		t.Error(got)
	}
	for path, mode := range map[string]fs.FileMode{"in/blob": 0o644, "lib/x.dylib": 0o755, "rt/GENERATE.md": 0o644, "rt/payload/bin/hao": 0o644} {
		if st, err := os.Stat(h.store(path)); err != nil || st.Mode() != mode {
			t.Errorf("%s: %v, %v", path, st, err)
		}
	}
	if st, _ := os.Stat(h.store("shim/ok.txt")); st.ModTime().Unix() != 1e9 {
		t.Error("the archive's times are lost")
	}
	out, err = h.place()
	if err != nil || fmt.Sprint(out.Kept) != "[blob lib shim runtime]" || len(out.Placed) != 0 {
		t.Errorf("again: %+v, %v", out, err)
	}
	// A run that stopped after the first of two moves: what it left is the archive's own, so the row is completed.
	if err := os.RemoveAll(h.store("rt/payload")); err != nil {
		t.Fatal(err)
	}
	if out, err := h.place(); err != nil || fmt.Sprint(out.Placed) != "[runtime]" {
		t.Errorf("completed: %+v, %v", out, err)
	}
	_ = os.RemoveAll(h.store("rt/payload"))
	write(t, h.store("rt/GENERATE.md"), []byte("someone's"), 0o644)
	h.refused("is there already and is another one")
}

func TestNothingThatIsThereIsOverwritten(t *testing.T) {
	h := newHao(t)
	h.file("downloads", "blob", []byte("pinned"), nil)
	h.row("common", "blob", digest([]byte("pinned"))+" store/blob\n")
	write(t, h.store("blob"), []byte("mine"), 0o644)
	h.refused("not overwritten")
	if b, _ := os.ReadFile(h.store("blob")); string(b) != "mine" {
		t.Error("it was overwritten")
	}
	_ = os.Remove(h.store("blob"))
	_ = os.Symlink("nowhere", h.store("blob"))
	h.refused("not overwritten")
	if to, _ := os.Readlink(h.store("blob")); to != "nowhere" {
		t.Error("a link that leads nowhere was replaced")
	}
}

func TestACacheThatChangedIsRefused(t *testing.T) {
	good := archive(t, false, member{name: "ok.txt", body: "ok"})
	for why, change := range map[string]func(string) error{
		"other bytes":   func(p string) error { return os.WriteFile(p, []byte("swapped"), 0o644) },
		"the same size": func(p string) error { return os.WriteFile(p, make([]byte, len(good)), 0o644) },
		"gone":          os.Remove,
		"a link": func(p string) error {
			return errors.Join(os.Rename(p, p+"-elsewhere"), os.Symlink(p+"-elsewhere", p))
		},
		"a pipe": func(p string) error { return errors.Join(os.Remove(p), unix.Mkfifo(p, 0o600)) },
	} {
		for _, format := range []string{"file", "tar"} {
			h := newHao(t)
			p := h.file("assets", "shim", good, map[string]any{"format": format})
			h.row("common", "shim", "- store/shim\n")
			if err := change(p); err != nil {
				t.Fatal(err)
			}
			h.refused("shim: ")
			if _, err := os.Lstat(h.store("shim")); err == nil {
				t.Errorf("%s, %s: placed", why, format)
			}
		}
	}
}

func TestWhatAReleaseMayNotSay(t *testing.T) {
	h := newHao(t)
	h.row("common", "shim", "- store/shim\n")
	for says, over := range map[string]map[string]any{
		"not a plain name":         {"row": "../x"},
		"not 64 lower-case hex":    {"sha256": "../" + strings.Repeat("a", 61)},
		"it has no size":           {"size": nil},
		"no input row":             {"row": "unknown"},
		"not the archive this hao": {},
	} {
		h.release["assets"] = []any{}
		h.classes["shim"] = map[string]any{"source_sha256": strings.Repeat("0", 64)}
		h.file("assets", "shim", []byte("x"), over)
		h.refused(says)
		if _, err := os.Stat(h.store("")); err == nil {
			t.Errorf("%s: something was written", says)
		}
	}
	h.release["assembly"] = "../test"
	h.refused("not a plain name")
}

func TestARowThatDoesNotCheckIsAProblem(t *testing.T) {
	h := newHao(t)
	h.file("assets", "shim", archive(t, false, member{name: "ok", body: "ok"}), map[string]any{"format": "tar"})
	h.row("common", "shim", strings.Repeat("0", 64)+" store/shim\n")
	h.refused("placed, but the row check fails")
}

func TestFilesMadeOnThisMac(t *testing.T) {
	h := newHao(t)
	h.classes["argbuf"] = map[string]any{"include": []string{"iCBE.dylib"}, "made_on_mac_files": []any{
		map[string]any{"path": "iCBE-real.dylib", "from_row": "src", "path_in_row": "a/iCBE.dylib"}}}
	h.classes["stubs"] = map[string]any{"made_on_mac_files": []any{map[string]any{"path": "stub", "from_row": "src", "producer": "tools/embed"}}}
	one := archive(t, false, member{name: "iCBE.dylib", body: "ours"})
	h.file("assets", "argbuf", one, map[string]any{"format": "tar"})
	h.file("assets", "stubs", archive(t, false, member{name: "x", body: "x"}), map[string]any{"format": "tar"})
	h.row("common", "argbuf", "# hash: release-files\n"+folderRow(t, map[string]string{"iCBE.dylib": "ours", "iCBE-real.dylib": "repaired"})+" store/argbuf\n")
	h.row("common", "stubs", folderRow(t, map[string]string{"x": "x", "stub": "made"})+" store/stubs\n")
	h.row("common", "src", folderRow(t, map[string]string{"a/iCBE.dylib": "repaired"})+" store/src\n")
	out, err := h.place()
	if err != nil || fmt.Sprint(out.Waiting) != "[argbuf stubs]" {
		t.Fatalf("%+v, %v", out, err)
	}
	// A source row that is there and wrong is not copied from.
	write(t, h.store("src/a/iCBE.dylib"), []byte("wrong"), 0o644)
	if out, err = h.place(); err != nil || fmt.Sprint(out.Waiting) != "[argbuf stubs]" {
		t.Errorf("%+v, %v", out, err)
	}
	if _, err := os.Stat(h.store("argbuf/iCBE-real.dylib")); err == nil {
		t.Error("copied out of a row that does not check")
	}
	write(t, h.store("src/a/iCBE.dylib"), []byte("repaired"), 0o644)
	write(t, h.store("argbuf/not-published"), []byte("outside the row's sha256"), 0o644)
	if out, err = h.place(); err != nil || fmt.Sprint(out.Kept, out.Waiting) != "[argbuf] [stubs]" {
		t.Errorf("%+v, %v", out, err)
	}
	write(t, h.store("stubs/stub"), []byte("made"), 0o644)
	if out, err = h.place(); err != nil || fmt.Sprint(out.Kept, out.Waiting) != "[argbuf stubs] []" {
		t.Errorf("%+v, %v", out, err)
	}
}

// finish runs Finish as a job.
func (h *hao) finish(waiting ...string) error {
	h.t.Helper()
	tree, err := OpenTree(h.top, "test")
	if err != nil {
		h.t.Fatal(err)
	}
	return jobs.Begin(context.Background(), work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: jobs.StepKit, Layer: "l"}}},
		func(run *jobs.Run) error {
			return run.Step(jobs.StepKit, func(ctx context.Context, rep *work.Report) error { return Finish(ctx, rep, tree, waiting) })
		}).Wait()
}

func TestFinishCompletesWhatWaited(t *testing.T) {
	h := newHao(t)
	h.classes["argbuf"] = map[string]any{"made_on_mac_files": []any{map[string]any{"path": "real", "from_row": "src", "path_in_row": "a/real"}}}
	h.classes["stubs"] = map[string]any{"made_on_mac_files": []any{map[string]any{"path": "stub", "from_row": "src", "producer": "tools/embed"}}}
	h.file("assets", "argbuf", archive(t, false, member{name: "ours", body: "ours"}), map[string]any{"format": "tar"})
	h.file("assets", "stubs", archive(t, false, member{name: "x", body: "x"}), map[string]any{"format": "tar"})
	h.row("common", "argbuf", folderRow(t, map[string]string{"ours": "ours", "real": "made"})+" store/argbuf\n")
	h.row("common", "stubs", folderRow(t, map[string]string{"x": "x", "stub": "made"})+" store/stubs\n")
	h.row("common", "src", folderRow(t, map[string]string{"a/real": "made"})+" store/src\n")
	out, err := h.place()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.finish(out.Waiting...); err == nil || !strings.Contains(err.Error(), "argbuf") {
		t.Errorf("finished without the row it is copied from: %v", err)
	}
	write(t, h.store("src/a/real"), []byte("made"), 0o644)
	if err := h.finish(out.Waiting...); err == nil || !strings.Contains(err.Error(), "stubs") || strings.Contains(err.Error(), "argbuf") {
		t.Errorf("the producer's file is not there: %v", err)
	}
	write(t, h.store("stubs/stub"), []byte("made"), 0o644)
	if err := h.finish(out.Waiting...); err != nil {
		t.Error(err)
	}
	if out, err = h.place(); err != nil || len(out.Waiting) > 0 {
		t.Errorf("%+v, %v", out, err)
	}
}

func TestAStoppedRunLeavesNothing(t *testing.T) {
	h := newHao(t)
	h.file("assets", "shim", archive(t, false, member{name: "ok", body: "ok"}), map[string]any{"format": "tar"})
	h.row("common", "shim", "- store/shim\n")
	h.stopped = true
	if _, err := h.place(); !errors.Is(err, work.ErrStopped) {
		t.Error(err)
	}
	if left, _ := os.ReadDir(h.store("")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(work.ErrStopped)
	root, _ := os.OpenRoot(t.TempDir())
	defer root.Close()
	if err := unpack(ctx, root, bytes.NewReader(archive(t, false, member{name: "a"})), 0); !errors.Is(err, work.ErrStopped) {
		t.Error(err)
	}
}

func TestACopyWhereCloningIsNotPossible(t *testing.T) {
	d := t.TempDir()
	src, dst := write(t, filepath.Join(d, "a"), []byte("abc"), 0o644), filepath.Join(d, "b")
	if err := duplicate(t.Context(), src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "abc" {
		t.Errorf("%q", b)
	}
	if err := os.Symlink(src, d+"/l"); err != nil {
		t.Fatal(err)
	}
	if duplicate(t.Context(), src, dst) == nil || duplicate(t.Context(), d+"/l", d+"/c") == nil {
		t.Error("a file was overwritten, or a link followed")
	}
}

func TestUnpackKeepsItsFolder(t *testing.T) {
	for name, c := range map[string]struct {
		strip int
		in    []member
		says  string // "": accepted
	}{
		"dots that stay in":       {0, []member{{name: "a/../b", body: "b"}}, ""},
		"a leading slash":         {0, []member{{name: "/b", body: "b"}}, ""},
		"dots that leave":         {0, []member{{name: "a/../../b"}}, "outside"},
		"dots behind the strip":   {1, []member{{name: "top/../b"}}, "outside"},
		"a device":                {0, []member{{name: "d", kind: tar.TypeChar}}, "not a file, folder or link"},
		"a pipe":                  {0, []member{{name: "d", kind: tar.TypeFifo}}, "not a file, folder or link"},
		"an absolute link":        {0, []member{{name: "l", link: "/etc", kind: tar.TypeSymlink}}, "leads outside"},
		"a link that leaves":      {0, []member{{name: "s/l", link: "../../x", kind: tar.TypeSymlink}}, "leads outside"},
		"a link to nothing":       {0, []member{{name: "s/l", link: "../nope/y", kind: tar.TypeSymlink}}, ""},
		"a link for the folder":   {0, []member{{name: ".", link: "x", kind: tar.TypeSymlink}}, "replace its folder"},
		"a hard link":             {1, []member{{name: "t/a", body: "a"}, {name: "t/b", link: "t/a", kind: tar.TypeLink}}, ""},
		"a hard link that leaves": {0, []member{{name: "b", link: "../a", kind: tar.TypeLink}}, "leads outside"},
		"an absolute hard link":   {0, []member{{name: "b", link: "/etc/hosts", kind: tar.TypeLink}}, "leads outside"},
		"a hard link to a link": {0, []member{{name: "d/l", link: "../x", kind: tar.TypeSymlink},
			{name: "m", link: "d/l", kind: tar.TypeLink}}, "not to a file"},
		"a link put higher up by another": {0, []member{{name: "a/b/up", link: "../..", kind: tar.TypeSymlink},
			{name: "a/b/up/l", link: "../../x", kind: tar.TypeSymlink}}, "leads outside"},
		"a file through a link that stays in": {0, []member{{name: "real/", kind: tar.TypeDir}, {name: "to", link: "real", kind: tar.TypeSymlink},
			{name: "to/f", body: "f"}}, ""},
		"a file twice": {0, []member{{name: "a"}, {name: "a"}}, "exists"},
	} {
		d := t.TempDir()
		root, err := os.OpenRoot(write(t, filepath.Join(d, "in/x"), nil, 0o644)[:len(d)+3])
		if err != nil {
			t.Fatal(err)
		}
		err = unpack(t.Context(), root, bytes.NewReader(archive(t, false, c.in...)), c.strip)
		root.Close()
		if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) {
			t.Errorf("%s: %v", name, err)
		}
		if out, _ := os.ReadDir(d); len(out) != 1 {
			t.Errorf("%s: something is outside the folder: %v", name, out)
		}
	}
	if err := unpack(t.Context(), nil, strings.NewReader("not an archive at all, and long enough to be read as one"), 0); err == nil {
		t.Error("accepted")
	}
}

// python runs this checkout's own lock.py or Python, the specification.
func python(t *testing.T, args ...string) string {
	t.Helper()
	p, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("no python3.14 here")
	}
	out, err := exec.Command(p, append([]string{"-I", "-B"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestHashesEqualPythons(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, "a"), []byte("abc"), 0o644)
	write(t, filepath.Join(d, "sub/b"), []byte("def"), 0o755)
	write(t, filepath.Join(d, "sub-x/é"), nil, 0o600)
	write(t, filepath.Join(d, "Z/deep/er"), []byte("z"), 0o4755)
	for _, l := range [][2]string{{"a", "ln"}, {"sub", "dirlink"}, {"gone", "sub/dangling"}} {
		if err := os.Symlink(l[0], filepath.Join(d, l[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Chmod(filepath.Join(d, "sub"), 0o750), os.Mkdir(filepath.Join(d, "empty"), 0o700)); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(checkout, "release/lock.py")
	for _, p := range []string{d, filepath.Join(d, "a")} {
		if got, want := hashOf(t, p), python(t, lock, "hash", p); got != want {
			t.Errorf("%s: %s, lock.py has %s", p, got, want)
		}
	}
	for _, c := range []Row{{only: []string{"sub/b", "Z"}}, {without: []string{"sub", "a"}}, {only: []string{"Z", "sub"}, without: []string{"Z/deep/"}}} {
		list := func(s []string) string {
			if s == nil {
				return "None"
			}
			return "['" + strings.Join(s, "','") + "']"
		}
		want := python(t, "-c", fmt.Sprintf("import runpy; print(runpy.run_path(%q)['row_sha256'](%q, %s, %s or ()))", lock, d, list(c.only), list(c.without)))
		if got, err := c.hashRow(t.Context(), d, nothing); err != nil || got != want {
			t.Errorf("%+v: %s, %v; lock.py has %s", c, got, err, want)
		}
	}
	// An archive unpacked here is the one Python's data filter unpacks.
	b := archive(t, true, member{name: "./t/set-id", body: "x", mode: 0o6777}, member{name: "t/no-owner-x", mode: 0o077},
		member{name: "t/d", kind: tar.TypeDir, mode: 0o700}, member{name: "t/l", link: "./d//x", kind: tar.TypeSymlink},
		member{name: "t/h", link: "t/set-id", kind: tar.TypeLink, mode: 0o6777}, member{name: "deep/er/f", mode: 0o444})
	src, ours, theirs := write(t, filepath.Join(d, "x.tar.gz"), b, 0o644), t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(ours)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := unpack(t.Context(), root, bytes.NewReader(b), 0); err != nil {
		t.Fatal(err)
	}
	python(t, "-c", fmt.Sprintf("import os, tarfile; os.umask(0o022); tarfile.open(%q).extractall(%q, filter='data')", src, theirs))
	if a, b := hashOf(t, ours), hashOf(t, theirs); a != b {
		t.Errorf("unpacked %s, Python %s", a, b)
	}
}

// A sha256 already taken stands for its file; every name, mode and other file is still the folder's own.
func TestHashKnownReadsOnlyWhatIsNotKnown(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, "a"), []byte("abc"), 0o644)
	write(t, filepath.Join(d, "sub/b"), []byte("def"), 0o755)
	var r Row
	want, err := r.Hash(t.Context(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	var read int64
	got, err := r.HashKnown(t.Context(), d, map[string]string{"sub/b": digest([]byte("def"))}, func(n int64) { read += n })
	if err != nil || got != want || read != 3 {
		t.Errorf("%s %v, %d bytes read; want %s", got, err, read, want)
	}
	if other, _ := r.HashKnown(t.Context(), d, map[string]string{"a": digest([]byte("abd"))}, nil); other == want {
		t.Error("the sha256 given for a is not what the folder's sha256 holds")
	}
	if err := os.Chmod(filepath.Join(d, "sub/b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if other, _ := r.HashKnown(t.Context(), d, map[string]string{"a": digest([]byte("abc")), "sub/b": digest([]byte("def"))}, nil); other == want {
		t.Error("a mode that changed is not seen")
	}
}

func TestRowsOfThisCheckout(t *testing.T) {
	tr, err := newTree(checkout)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	_ = filepath.WalkDir(filepath.Join(checkout, "release/inputs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if es, _ := os.ReadDir(p); slices.ContainsFunc(es, func(e fs.DirEntry) bool { return e.IsDir() }) {
			return nil // golden, and the folder itself
		}
		rows, err := tr.Rows(p)
		if err != nil {
			t.Error(err)
		}
		for _, r := range rows {
			if n++; r.err != nil || r.SHA256 != "-" && !hex64.MatchString(r.SHA256) || !filepath.IsAbs(r.Path) {
				t.Errorf("%+v", r)
			}
		}
		return nil
	})
	if n < 100 {
		t.Errorf("only %d rows", n)
	}
}

// lockWith is a lock folder with one row, "r".
func lockWith(t *testing.T, text string) Row {
	t.Helper()
	d := t.TempDir()
	write(t, filepath.Join(d, "r"), []byte(text), 0o644)
	rows, err := (&Tree{top: "/top"}).Rows(d)
	if err != nil {
		t.Fatal(err)
	}
	return rows["r"]
}

func TestRowFiles(t *testing.T) {
	tr, d := &Tree{top: "/top"}, t.TempDir()
	home, _ := os.UserHomeDir()
	one := write(t, filepath.Join(d, "one.lock"), []byte("# header\nkdk abc /a/b   # note\ntree - ~/x\nrel - store/y\n"), 0o644)
	rows, err := tr.Rows(one)
	if err != nil || rows["kdk"].SHA256 != "abc" || rows["kdk"].Path != "/a/b" || rows["tree"].Path != home+"/x" || rows["rel"].Path != "/top/store/y" {
		t.Errorf("%+v, %v", rows, err)
	}
	for says, text := range map[string]string{"twice": "kdk - /a\nkdk - /b\n", "bad row": "kdk onlytwo\n"} {
		if _, err := tr.Rows(write(t, one, []byte(text), 0o644)); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", says, err)
		}
	}
	if err := lockWith(t, "# hash: release-files\n- /x\n").Check(t.Context(), nothing); err == nil || !strings.Contains(err.Error(), "no include list") {
		t.Error(err)
	}
	if r := lockWith(t, "# hash: without a b/c  # why\n- /x\n"); fmt.Sprint(r.without) != "[a b/c]" {
		t.Errorf("%v", r.without)
	}
	// # hash: payload-only ignores prose changes in manifest.json and build.json while still hashing payload/.
	po := filepath.Join(d, "po")
	write(t, filepath.Join(po, "payload/bin"), []byte("v1"), 0o755)
	write(t, filepath.Join(po, "manifest.json"), []byte(`{"declaration":"old prose"}`), 0o644)
	write(t, filepath.Join(po, "build.json"), []byte(`{"date":"2026"}`), 0o644)
	poRow := lockWith(t, "# hash: payload-only\n- "+po+"\n")
	sum1, err := poRow.Hash(t.Context(), po, nothing)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(po, "manifest.json"), []byte(`{"declaration":"new prose after repo reorg"}`), 0o644)
	write(t, filepath.Join(po, "build.json"), []byte(`{"date":"2027"}`), 0o644)
	sum2, err := poRow.Hash(t.Context(), po, nothing)
	if err != nil || sum2 != sum1 {
		t.Fatalf("payload-only hash changed on manifest/build prose edit: %s != %s (err=%v)", sum2, sum1, err)
	}
	write(t, filepath.Join(po, "payload/bin"), []byte("v2"), 0o755)
	if sum3, err := poRow.Hash(t.Context(), po, nothing); err != nil || sum3 == sum1 {
		t.Fatalf("payload-only hash missed payload change: %s == %s (err=%v)", sum3, sum1, err)
	}
	write(t, filepath.Join(d, "lock/bad"), []byte("only-one-field\n"), 0o644)
	if _, err := tr.Rows(filepath.Join(d, "lock")); err == nil || !strings.Contains(err.Error(), "want one line") {
		t.Error(err)
	}
	write(t, filepath.Join(d, "lock/bad"), []byte("- /x\n"), 0o644)
	write(t, filepath.Join(d, "lock/.hidden"), []byte("x"), 0o644)
	if rows, err := tr.Rows(filepath.Join(d, "lock")); err != nil || len(rows) != 1 {
		t.Error(rows, err)
	}
	for says, r := range map[string]Row{"is not there": {SHA256: digest(nil), Path: d + "/gone"}, "is not " + digest(nil): {SHA256: digest(nil), Path: one}} {
		if err := r.Check(t.Context(), nothing); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", says, err)
		}
	}
}

func TestPayloadRows(t *testing.T) {
	pl := t.TempDir()
	manifest := func(over map[string]any) string {
		m := map[string]any{"version": "26B131-abc", "commit": strings.Repeat("a", 40), "clean": true, "os_build": "26B131", "cache_uuid": "U",
			"units_version": "u", "units_sha256": strings.Repeat("b", 64), "layout_version": 1, "files": map[string]string{"libhao.dylib": digest([]byte("hao"))}}
		for k, v := range over {
			if m[k] = v; v == nil {
				delete(m, k)
			}
		}
		b, _ := json.Marshal(m)
		write(t, filepath.Join(pl, "payload-manifest.json"), b, 0o644)
		return digest(b)
	}
	write(t, filepath.Join(pl, "libhao.dylib"), []byte("hao"), 0o644)
	later := map[string]any{"files": map[string]string{"libhao.dylib": digest([]byte("hao")), "later/x.bin": digest([]byte("x"))}}
	good := "# check: payload os_build=26B131 layout_version=1"
	for _, c := range []struct {
		over  map[string]any
		lines string
		says  string
	}{
		{nil, good, ""},
		{nil, good + " manifest_sha256=" + manifest(nil), ""},
		{nil, "# a plain comment about a check", ""},
		{nil, "# check: payload os_build=26A428 layout_version=1", "OS build"},
		{nil, "# check: payload os_build=26B131 layout_version=2", "install-layout"},
		{nil, good + " manifest_sha256=" + strings.Repeat("0", 64), "is not"},
		{nil, "# check: payload layout_version=1", "needs os_build"},
		{nil, "# check: nonsense", "unknown check"},
		{nil, "# check: payload os_build", "bad check line"},
		{map[string]any{"clean": false}, good, "dirty"},
		{map[string]any{"commit": nil}, good, "lacks commit"},
		{later, good, "later/x.bin is listed but missing"},
		{later, good + "\n# hash: without later", ""},
		{map[string]any{"files": map[string]string{"libhao.dylib": digest(nil)}}, good, "does not match"},
		{map[string]any{"files": map[string]string{"../x": digest(nil)}}, good, "not a path inside"},
	} {
		manifest(c.over)
		err := lockWith(t, c.lines+"\n- "+pl+"\n").Check(t.Context(), nothing)
		if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) {
			t.Errorf("%s %v: %v", c.lines, c.over, err)
		}
	}
	write(t, filepath.Join(pl, "later/x.bin"), []byte("wrong"), 0o644) // left out of the hash, and still checked when there
	manifest(later)
	if err := lockWith(t, good+"\n# hash: without later\n- "+pl+"\n").Check(t.Context(), nothing); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Error(err)
	}
	// A payload row with a pinned tree hash checks both the tree and the manifest while reading each covered file once.
	os.RemoveAll(filepath.Join(pl, "later"))
	manifest(nil)
	sum := hashOf(t, pl)
	r := lockWith(t, good+"\n"+sum+" "+pl+"\n")
	if err := r.Check(t.Context(), nothing); err != nil {
		t.Fatalf("pinned payload check: %v", err)
	}
	collected := map[string]string{}
	if _, err := r.hashWith(t.Context(), pl, nil, collected, nothing); err != nil {
		t.Fatal(err)
	}
	var reread int64
	if bad := r.payload(t.Context(), r.checks[0], nil, collected, func(n int64) { reread += n }); len(bad) != 0 || reread != 0 {
		t.Errorf("payload reread %d bytes, bad=%v", reread, bad)
	}
}

func TestOwners(t *testing.T) {
	t.Setenv("SUDO_UID", "")
	d, _ := filepath.EvalSymlinks(t.TempDir())
	write(t, filepath.Join(d, "a/b/f"), []byte("x"), 0o644)
	if err := errors.Join(os.Mkdir(filepath.Join(d, "c"), 0o755), os.Symlink(d+"/a/b", d+"/c/jump"), os.Symlink(d+"/c/jump/f", d+"/link"),
		os.Symlink("loop", d+"/loop")); err != nil {
		t.Fatal(err)
	}
	if err := owned(d+"/link", os.Geteuid()); err != nil {
		t.Error(err)
	}
	if err := owned(d+"/link", os.Geteuid()+1); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Error(err)
	}
	t.Setenv("SUDO_UID", fmt.Sprint(os.Geteuid()))
	if err := owned(d+"/link", 0); err != nil {
		t.Error(err)
	}
	names, err := onTheWay(d + "/c/jump/../x") // a/x, as the system takes it; not c/x
	if err != nil || names[len(names)-1] != d+"/a/x" || !slices.Contains(names, d+"/a/b") {
		t.Errorf("%v, %v", names, err)
	}
	if _, err := onTheWay(d + "/loop"); err == nil {
		t.Error("a loop has an end")
	}
}

// HAO_TEST_RELEASE is a release.json, HAO_TEST_CACHE the cache it was fetched into, and HAO_TEST_TOP a copy of a hao tree
// whose store may be written.
func TestARealRelease(t *testing.T) {
	path, cache, top := os.Getenv("HAO_TEST_RELEASE"), os.Getenv("HAO_TEST_CACHE"), os.Getenv("HAO_TEST_TOP")
	if path == "" || cache == "" || top == "" {
		t.Skip("HAO_TEST_RELEASE, HAO_TEST_CACHE and HAO_TEST_TOP are not set")
	}
	release, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	j := jobs.Begin(t.Context(), work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: jobs.StepPlace, Layer: "l"}}}, func(run *jobs.Run) error {
		return run.Step(jobs.StepPlace, func(ctx context.Context, rep *work.Report) error {
			rep.Phases(2)
			out, err := All(ctx, rep, top, release, cache)
			if out != nil {
				t.Logf("placed %d, kept %d, waiting %v, missing %d", len(out.Placed), len(out.Kept), out.Waiting, len(out.Missing))
			}
			return err
		})
	})
	began, last := time.Now(), ""
	for batch := range j.Events() {
		for _, e := range batch {
			if p, ok := e.(work.Progress); ok {
				if p.Done > p.Total {
					t.Errorf("%s: %d of %d bytes", p.Phase, p.Done, p.Total)
				}
				last = fmt.Sprintf("%s: %d of %d bytes", p.Phase, p.Done, p.Total)
			}
		}
	}
	t.Logf("%.1f s; last: %s", time.Since(began).Seconds(), last)
	if err := j.Wait(); err != nil {
		t.Fatal(err)
	}
}
