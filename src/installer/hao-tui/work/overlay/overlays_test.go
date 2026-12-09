package overlay_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/overlay"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

func writeOverlay(t *testing.T, dir string, manifest map[string]any, files map[string]string) string {
	t.Helper()
	must(t, os.MkdirAll(dir, 0o755))
	for rel, content := range files {
		p := filepath.Join(dir, "files", filepath.FromSlash(rel))
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(content), 0o644))
	}
	b, err := json.Marshal(manifest)
	must(t, errors.Join(err, os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)))
	return dir
}

type fakeSetter struct {
	calls []string
}

func (f *fakeSetter) Chown(at overlay.Place, _ vol.Node, uid, gid int) error {
	f.calls = append(f.calls, fmt.Sprintf("chown %s %d:%d", at.Path, uid, gid))
	return nil
}

func (f *fakeSetter) Chflags(at overlay.Place, _ vol.Node, flags uint32) error {
	f.calls = append(f.calls, fmt.Sprintf("chflags %s %#x", at.Path, flags))
	return nil
}

func TestApplyOverlays(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	must(t, os.MkdirAll(filepath.Join(target, "private/etc"), 0o755))
	must(t, os.WriteFile(filepath.Join(target, "private/etc/passwd"), []byte("root:*:0:0::/var/root:/bin/sh\n_svc:*:88:88::/:/usr/bin/false\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(target, "private/etc/group"), []byte("wheel:*:0:root\n_svc:*:88:\n"), 0o644))
	// Existing directory keeps its mode (livepatch.py never alters pre-existing dirs)
	must(t, os.MkdirAll(filepath.Join(target, "usr/local"), 0o700))
	must(t, os.Chmod(filepath.Join(target, "usr/local"), 0o700))
	// Existing matching symlink is left untouched; differing symlink is replaced
	must(t, os.Symlink("same-target", filepath.Join(target, "usr/local/same")))
	must(t, os.Symlink("old-target", filepath.Join(target, "usr/local/changed")))

	packed := strings.Repeat("compressible ", 2000)
	o0 := writeOverlay(t, filepath.Join(dir, "o0"), map[string]any{
		"format": 1, "pack": "rec-a", "phase": "installer",
		"dirs": map[string]any{
			"usr/local":      map[string]any{"mode": "0755", "owner": "root:wheel", "mtime": 1700000001},
			"usr/local/bin":  map[string]any{"mode": "0750", "owner": "_svc:_svc", "mtime": 1700000002, "xattrs": map[string]any{"hao.dir": "0102"}},
			"usr/local/only": map[string]any{"mode": "0711", "owner": "root:wheel", "mtime": 1700000003},
		},
		"files": map[string]any{
			"usr/local/bin/tool": map[string]any{
				"sha256": sum("tool-bytes"), "mode": "0755", "owner": "root:wheel",
				"flags": []any{"restricted", "hidden"}, "xattrs": map[string]any{"com.hao.tag": "cafe"},
			},
			"usr/local/bin/packed": map[string]any{
				"sha256": sum(packed), "mode": "0644", "owner": "root:wheel", "flags": []any{"compressed"},
			},
		},
		"links": map[string]any{
			"usr/local/same":    map[string]any{"target": "same-target", "owner": "root:wheel"},
			"usr/local/changed": map[string]any{"target": "bin/tool", "owner": "root:wheel", "mtime": 1700000010},
		},
	}, map[string]string{
		"usr/local/bin/tool":   "tool-bytes",
		"usr/local/bin/packed": packed,
	})
	o1 := writeOverlay(t, filepath.Join(dir, "o1"), map[string]any{
		"format": 1, "pack": "rec-b", "phase": "live-capable",
		"dirs": map[string]any{
			"usr/local/bin": map[string]any{"mode": "0700", "owner": "0:0"}, // first overlay wins
		},
		"files": map[string]any{
			"usr/local/extra": map[string]any{"sha256": sum("extra"), "mode": "0640", "owner": "_svc:wheel"},
		},
		"links": map[string]any{
			"usr/local/newlink": map[string]any{"target": "extra", "owner": "0:0"},
		},
	}, map[string]string{
		"usr/local/extra": "extra",
	})

	set := &fakeSetter{}
	rec, err := overlay.ApplyOverlays(t.Context(), []string{o0, o1}, target, &overlay.OverlayOptions{
		Attr: &overlay.Attributes{Privileged: true, Set: set},
	})
	must(t, err)
	if len(rec.Files) != 3 || len(rec.Links) != 3 {
		t.Fatalf("got %d files, %d links", len(rec.Files), len(rec.Links))
	}
	for _, f := range rec.Files {
		if len(f.NotSet) != 0 {
			t.Errorf("%s not_set: %v", f.Path, f.NotSet)
		}
	}
	for _, l := range rec.Links {
		if len(l.NotSet) != 0 {
			t.Errorf("link %s not_set: %v", l.Path, l.NotSet)
		}
	}
	// Pre-existing usr/local kept 0700; new usr/local/bin got o0's 0750 (not o1's 0700) and mtime
	stExist, err := os.Lstat(filepath.Join(target, "usr/local"))
	must(t, err)
	if stExist.Mode().Perm() != 0o700 {
		t.Errorf("existing dir mode changed: %o", stExist.Mode().Perm())
	}
	stBin, err := os.Lstat(filepath.Join(target, "usr/local/bin"))
	must(t, err)
	if stBin.Mode().Perm() != 0o750 || stBin.ModTime().Unix() != 1700000002 {
		t.Errorf("new dir usr/local/bin: mode=%o mtime=%d", stBin.Mode().Perm(), stBin.ModTime().Unix())
	}
	stOnly, err := os.Lstat(filepath.Join(target, "usr/local/only"))
	must(t, err)
	if stOnly.Mode().Perm() != 0o711 || stOnly.ModTime().Unix() != 1700000003 {
		t.Errorf("empty dir usr/local/only: mode=%o mtime=%d", stOnly.Mode().Perm(), stOnly.ModTime().Unix())
	}
	gotLink, err := os.Readlink(filepath.Join(target, "usr/local/changed"))
	must(t, err)
	if gotLink != "bin/tool" {
		t.Errorf("changed link -> %q", gotLink)
	}
	gotPacked, err := os.ReadFile(filepath.Join(target, "usr/local/bin/packed"))
	must(t, err)
	if string(gotPacked) != packed {
		t.Errorf("packed bytes differ")
	}
	var xbuf [16]byte
	xn, err := unix.Getxattr(filepath.Join(target, "usr/local/bin/tool"), "com.hao.tag", xbuf[:])
	must(t, err)
	if xn != 2 || xbuf[0] != 0xca || xbuf[1] != 0xfe {
		t.Errorf("xattr com.hao.tag: %x", xbuf[:xn])
	}
	joined := strings.Join(set.calls, "\n")
	for _, want := range []string{
		"chown usr/local/bin 88:88",
		"chown usr/local/bin/tool 0:0",
		"chflags usr/local/bin/tool 0x88000",
		"chown usr/local/extra 88:0",
		"chown usr/local/changed 0:0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
}

func TestApplyOverlaysNonRootReportsNotSet(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	must(t, os.MkdirAll(target, 0o755))
	o := writeOverlay(t, filepath.Join(dir, "o"), map[string]any{
		"format": 1, "pack": "rec", "phase": "installer",
		"files": map[string]any{
			"a": map[string]any{"sha256": sum("a"), "mode": "0644", "owner": "0:0", "flags": []any{"restricted"}},
		},
		"links": map[string]any{
			"l": map[string]any{"target": "a", "owner": "0:0"},
		},
	}, map[string]string{"a": "a"})
	rec, err := overlay.ApplyOverlays(t.Context(), []string{o}, target, &overlay.OverlayOptions{
		Attr: &overlay.Attributes{Privileged: false},
	})
	must(t, err)
	if len(rec.Files) != 1 || len(rec.Files[0].NotSet) == 0 {
		t.Errorf("expected file not_set, got %+v", rec.Files)
	}
	if len(rec.Links) != 1 || len(rec.Links[0].NotSet) == 0 {
		t.Errorf("expected link not_set, got %+v", rec.Links)
	}
}

func TestApplyOverlaysRefusals(t *testing.T) {
	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	baseManifest := func() map[string]any {
		return map[string]any{
			"format": 1, "pack": "p0", "phase": "installer",
			"files": map[string]any{"a": map[string]any{"sha256": sum("a"), "mode": "0644", "owner": me}},
		}
	}
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, dir, target string) []string
		want    string
		badPath bool
	}{
		{
			name: "bad format",
			setup: func(t *testing.T, dir, _ string) []string {
				m := baseManifest()
				m["format"] = 2
				return []string{writeOverlay(t, filepath.Join(dir, "o"), m, map[string]string{"a": "a"})}
			},
			want: "not an overlay manifest",
		},
		{
			name: "bad phase",
			setup: func(t *testing.T, dir, _ string) []string {
				m := baseManifest()
				m["phase"] = "unknown"
				return []string{writeOverlay(t, filepath.Join(dir, "o"), m, map[string]string{"a": "a"})}
			},
			want: "not an overlay manifest",
		},
		{
			name: "link escapes target",
			setup: func(t *testing.T, dir, _ string) []string {
				m := baseManifest()
				m["links"] = map[string]any{"../../escaped": map[string]any{"target": "/etc"}}
				return []string{writeOverlay(t, filepath.Join(dir, "o"), m, map[string]string{"a": "a"})}
			},
			want: "leaves the volume", badPath: true,
		},
		{
			name: "absolute link path",
			setup: func(t *testing.T, dir, _ string) []string {
				m := baseManifest()
				m["links"] = map[string]any{"/private/tmp/bad": map[string]any{"target": "/etc"}}
				return []string{writeOverlay(t, filepath.Join(dir, "o"), m, map[string]string{"a": "a"})}
			},
			want: "is absolute", badPath: true,
		},
		{
			name: "duplicate file across packs",
			setup: func(t *testing.T, dir, _ string) []string {
				m0 := baseManifest()
				m1 := baseManifest()
				m1["pack"] = "p1"
				return []string{
					writeOverlay(t, filepath.Join(dir, "o0"), m0, map[string]string{"a": "a"}),
					writeOverlay(t, filepath.Join(dir, "o1"), m1, map[string]string{"a": "a"}),
				}
			},
			want: "a is in packs p0 and p1",
		},
		{
			name: "tampered staged file",
			setup: func(t *testing.T, dir, _ string) []string {
				return []string{writeOverlay(t, filepath.Join(dir, "o"), baseManifest(), map[string]string{"a": "tampered"})}
			},
			want: "sha256",
		},
		{
			name: "link over existing regular file",
			setup: func(t *testing.T, dir, target string) []string {
				must(t, os.WriteFile(filepath.Join(target, "keep"), []byte("keep"), 0o644))
				m := baseManifest()
				m["links"] = map[string]any{"keep": map[string]any{"target": "a", "owner": me}}
				return []string{writeOverlay(t, filepath.Join(dir, "o"), m, map[string]string{"a": "a"})}
			},
			want: "not replacing it",
		},
		{
			name: "symlink in parent path on target",
			setup: func(t *testing.T, dir, target string) []string {
				must(t, os.Symlink("/tmp", filepath.Join(target, "sub")))
				m := map[string]any{
					"format": 1, "pack": "p0", "phase": "installer",
					"files": map[string]any{"sub/x": map[string]any{"sha256": sum("x"), "mode": "0644", "owner": me}},
				}
				return []string{writeOverlay(t, filepath.Join(dir, "o"), m, map[string]string{"sub/x": "x"})}
			},
			want: "a patch never writes through one",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "target")
			must(t, os.MkdirAll(target, 0o755))
			dirs := tc.setup(t, dir, target)
			before := list(t, target)
			_, err := overlay.ApplyOverlays(context.Background(), dirs, target, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want substring %q", err, tc.want)
			}
			if tc.badPath && !errors.Is(err, overlay.ErrBadPath) {
				t.Errorf("expected ErrBadPath, got %v", err)
			}
			after := list(t, target)
			if len(before) != len(after) {
				t.Errorf("target changed after refusal: before %d, after %d", len(before), len(after))
			}
		})
	}
}

// TestApplyOverlaysHarness runs ApplyOverlays against real overlays for host parity & timing proofs when
// HAO_1B_TARGET and HAO_1B_OVERLAYS (colon-separated) are set. If HAO_1B_FAKE_ROOT is set, records chown/chflags
// calls to that path instead of invoking them as non-root.
func TestApplyOverlaysHarness(t *testing.T) {
	target := os.Getenv("HAO_1B_TARGET")
	overlaysEnv := os.Getenv("HAO_1B_OVERLAYS")
	if target == "" || overlaysEnv == "" {
		t.Skip("set HAO_1B_TARGET and HAO_1B_OVERLAYS for the 1B parity proof")
	}
	dirs := strings.Split(overlaysEnv, ":")
	var opts *overlay.OverlayOptions
	var recCalls *fakeSetter
	if callFile := os.Getenv("HAO_1B_FAKE_ROOT"); callFile != "" {
		recCalls = &fakeSetter{}
		opts = &overlay.OverlayOptions{Attr: &overlay.Attributes{Privileged: true, Set: recCalls}}
	}
	rec, err := overlay.ApplyOverlays(t.Context(), dirs, target, opts)
	must(t, err)
	if callFile := os.Getenv("HAO_1B_FAKE_ROOT"); callFile != "" {
		must(t, os.WriteFile(callFile, []byte(strings.Join(recCalls.calls, "\n")+"\n"), 0o644))
	}
	notSet := 0
	for _, f := range rec.Files {
		if len(f.NotSet) > 0 {
			notSet++
		}
	}
	for _, l := range rec.Links {
		if len(l.NotSet) > 0 {
			notSet++
		}
	}
	t.Logf("applied %d files, %d links, %d folders (%d with not_set)", len(rec.Files), len(rec.Links), len(rec.Folders), notSet)
}
