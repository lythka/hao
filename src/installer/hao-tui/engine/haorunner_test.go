package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// touch makes an empty file and its folders, executable as a release's Python is.
func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

// A user's Mac has the folder the bootstrap made (kit and runtime side by side) and no other Python.
func TestAReleaseRunsItsOwnHaoOnItsOwnPython(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", filepath.Join(dir, "empty"))
	top := filepath.Join(dir, "hao-v0.0.1", "kit")
	if _, ok := FindHao(top, false); ok {
		t.Fatal("found a hao where there is none")
	}
	touch(t, filepath.Join(top, "tools", "hao", "hao"))
	py := filepath.Join(dir, "hao-v0.0.1", "runtime", "python", "bin", "python3.12")
	touch(t, py)
	h, ok := FindHao(top, false)
	if want := py + " -I -B " + filepath.Join(top, "tools", "hao", "hao"); !ok || strings.Join(h.Argv, " ") != want {
		t.Fatalf("got %v %q, want %q", ok, h.Argv, want)
	}
}

// hao refuses --unsigned outside a checkout, so a release must never be started with it.
func TestUnsignedIsOnlyForACheckoutWithoutASignature(t *testing.T) {
	top, rel := t.TempDir(), filepath.Join(t.TempDir(), "release.json")
	if UnsignedFlag(top, rel) {
		t.Error("a release's hao was told --unsigned")
	}
	touch(t, filepath.Join(top, ".git"))
	if !UnsignedFlag(top, rel) {
		t.Error("a checkout with an unsigned release was not told")
	}
	touch(t, rel+".sig")
	if UnsignedFlag(top, rel) {
		t.Error("a signed release was called unsigned")
	}
}

func TestAnImageFileTakesTheDrivesPlace(t *testing.T) {
	r := HaoCreate{Image: "/i/stick.img", Shared: "stock"}
	got := strings.Join(r.Args(Job{Drive: Drive{ID: "disk4"}, Choice: Choice{Kind: "model", Model: "MacBookPro9,2"}}), " ")
	if want := "create-installer --image /i/stick.img --model MacBookPro9,2 --shared-cache stock"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if r.Authorize() == nil {
		t.Error("the password is not asked before the run: hao cannot ask for it behind the app")
	}
}

// "signed" on screen needs a signature file, and the stock form must not promise a rebuilt cache.
func TestTheReleaseSaysOnlyWhatItHas(t *testing.T) {
	p := filepath.Join(t.TempDir(), "release.json")
	if err := os.WriteFile(p, []byte(`{"version":"v0","hao_runtime":"fold","cache_rebuild":{"space_bytes":1},
		"hao_runtime_archives":[{"row":"hao_runtime","commit":"stock"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRelease(p)
	if err != nil || r.Signed() {
		t.Fatalf("no signature beside it, yet signed=%v (%v)", r.Signed(), err)
	}
	if r.UseShared("rebuilt"); r.CacheRebuild == nil || r.HaoRuntime != "fold" {
		t.Error("the rebuilt form changed")
	}
	if r.UseShared("stock"); r.CacheRebuild != nil || r.HaoRuntime != "stock" {
		t.Errorf("the stock form: %+v, runtime %s", r.CacheRebuild, r.HaoRuntime)
	}
	touch(t, p+".sig")
	if r, _ = LoadRelease(p); !r.Signed() {
		t.Error("a signature is beside it, yet not signed")
	}
}

// A child frozen on a terminal read (sudo asking behind the app) must still end when the user stops the run.
func TestStoppingEndsAFrozenChild(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, in := StreamProgram(ctx, []string{"/bin/sh", "-c", "echo app=$HAO_APP; kill -STOP $$; echo never"})
	defer in.Close()
	if e := <-ch; e.Str("text") != "app=1" {
		t.Fatalf("hao was not told the app runs it: %v", e)
	}
	time.Sleep(200 * time.Millisecond) // the shell stops itself
	start := time.Now()
	cancel()
	for e := range ch {
		if e.Str("text") == "never" {
			t.Error("the child went on instead of ending")
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("stopping took %v", d)
	}
}

// The install command has the release's archive already: the plan must not call it a download.
func TestTheArchiveTheInstallCommandFetchedIsNotADownload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "abc")
	if err := os.WriteFile(p, []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &Release{Bundle: &Asset{File: "hao.tar", SHA256: "abc", Size: 4}, Assets: []Asset{{File: "x", SHA256: "x", Size: 2, Bundle: "hao.tar"}}}
	if n, b := Missing(r, t.TempDir()); n != 1 || b != 4 {
		t.Fatalf("without it: %d files, %d bytes", n, b)
	}
	t.Setenv("HAO_BUNDLE", p)
	if n, b := Missing(r, t.TempDir()); n != 0 || b != 0 {
		t.Errorf("with it: %d files, %d bytes", n, b)
	}
	r.Bundle.Size = 5
	if n, _ := Missing(r, t.TempDir()); n != 1 {
		t.Error("another file was taken for the archive")
	}
}
