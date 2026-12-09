package root

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// census is a Mac that only lists and detaches images: IMAGES are the paths and their disks.
type census struct {
	images  map[string]string
	fails   func(command string) bool
	removed []string
}

func (c *census) run(_ context.Context, q call) ([]byte, error) {
	j := strings.Join(q.argv, " ")
	if c.fails != nil && c.fails(j) {
		return nil, errors.New("failed")
	}
	if q.argv[1] == "detach" {
		c.removed = append(c.removed, j)
		return nil, nil
	}
	var list []any
	for path, dev := range c.images {
		list = append(list, map[string]any{"image-path": path, "system-entities": []any{map[string]any{"dev-entry": dev + "s1"}, map[string]any{"dev-entry": dev}}})
	}
	if list == nil {
		list = []any{}
	}
	return engine.EncodePlist(map[string]any{"images": list}), nil
}

func recoveryOn(c *census) *recovery {
	r := newRecovery(c.run, func(string, int64, int64) {}, func(string) {})
	r.pause = func(context.Context, time.Duration) error { return nil }
	return r
}

func TestOnlyThePrivateImageIsDetached(t *testing.T) {
	mine, other := "/private/tmp/hao-recovery-1/writable.dmg", "/another/image.dmg"
	c := &census{images: map[string]string{other: "/dev/disk8", mine: "/dev/disk9"}}
	must(t, recoveryOn(c).letGo(t.Context(), mine, true))
	if got := strings.Join(c.removed, "; "); got != "hdiutil detach /dev/disk9" {
		t.Error(got)
	}
	c.removed, c.fails = nil, func(j string) bool { return j == "hdiutil detach /dev/disk9" }
	must(t, recoveryOn(c).letGo(t.Context(), mine, true))
	if got := strings.Join(c.removed, "; "); got != "hdiutil detach -force /dev/disk9" {
		t.Error(got)
	}
}

// Deleting the folder while its image may be mounted would empty the mounted system.
func TestTheFolderIsKeptWhileItsImageMayBeAttached(t *testing.T) {
	for name, spoil := range map[string]func(c *census, r *recovery, dir string){
		"still attached": func(c *census, _ *recovery, dir string) {
			c.images = map[string]string{filepath.Join(dir, "writable.dmg"): "/dev/disk9"}
		},
		"nobody can say":      func(c *census, _ *recovery, _ string) { c.fails = func(string) bool { return true } },
		"the detach failed":   func(_ *census, r *recovery, _ string) { r.unsure = errors.New("busy") },
		"everything is clear": nil,
	} {
		dir := resolved(t.TempDir()) + "/hao-recovery-1"
		must(t, os.Mkdir(dir, 0o700))
		must(t, os.WriteFile(dir+"/writable.dmg", nil, 0o600))
		c := &census{}
		r := recoveryOn(c)
		if spoil != nil {
			spoil(c, r, dir)
		}
		err := r.clear(t.Context(), dir)
		if kept := exists(dir + "/writable.dmg"); kept != (spoil != nil) || (err != nil) != kept || (r.retained == dir) != kept {
			t.Errorf("%s: kept %v, %v", name, kept, err)
		}
	}
}

func TestTheFolderIsMadeWhereNobodyElseCanReplaceIt(t *testing.T) {
	r := recoveryOn(&census{})
	r.tmp = t.TempDir()
	must(t, os.Chmod(r.tmp, 0o777))
	if dir, err := r.folder(); err == nil {
		t.Error("made", dir, "where everybody can rename it")
	}
	must(t, os.Chmod(r.tmp, 0o777|os.ModeSticky))
	dir, err := r.folder()
	must(t, err)
	if i, err := os.Stat(dir); err != nil || i.Mode().Perm() != 0o700 {
		t.Error(i.Mode(), err)
	}
	link := t.TempDir() + "/tmp"
	must(t, os.Symlink(r.tmp, link))
	if r.tmp = link; true {
		if _, err := r.folder(); err == nil {
			t.Error("followed a link")
		}
	}
}

func TestARecoveryRequestIsChecked(t *testing.T) {
	good := []sentFile{{baseFile, 1}, {"overlays/0/manifest.json", 1}, {"overlays/0/files/a b/c", 0}, {"overlays/1/manifest.json", 1}}
	if n, err := (&recoveryRequest{good}).check(); n != 2 || err != nil {
		t.Error(n, err)
	}
	for _, bad := range []sentFile{{"/etc/passwd", 1}, {"../x", 1}, {"overlays/0/files/../../../x", 1}, {"overlays/0/files//x", 1}, {"overlays/0/other", 1},
		{"overlays/5/manifest.json", 1}, {"overlays/7/files/x", 1}, {"overlays/02/manifest.json", 1}, {"python.tar.gz", 1}, {"livepatch.py", 1},
		{"python/bin/python3.12", 1}, {"state/x", 1}, {baseFile, 1},
		{"overlays/0/files/x", -1}, {"overlays/0/files/x", maxBytes + 1}, {"overlays/0/files/x", maxBytes}} {
		if _, err := (&recoveryRequest{append(good[:len(good):len(good)], bad)}).check(); err == nil {
			t.Errorf("%+v: accepted", bad)
		}
	}
	if _, err := (&recoveryRequest{good[1:]}).check(); err == nil {
		t.Errorf("without %s: accepted", good[0].Name)
	}
	// a file that ends early is not taken for a whole one
	if _, err := io.ReadAll(&exactly{r: strings.NewReader("ab"), left: 3}); err != io.ErrUnexpectedEOF {
		t.Error(err)
	}
}

func TestClearWaitsForTransientAttachment(t *testing.T) {
	dir := resolved(t.TempDir()) + "/hao-recovery-1"
	must(t, os.Mkdir(dir, 0o700))
	must(t, os.WriteFile(dir+"/writable.dmg", nil, 0o600))
	calls := 0
	c := &census{images: map[string]string{filepath.Join(dir, "writable.dmg"): "/dev/disk9"}}
	r := newRecovery(func(ctx context.Context, q call) ([]byte, error) {
		calls++
		if calls >= 3 {
			c.images = nil
		}
		return c.run(ctx, q)
	}, func(string, int64, int64) {}, func(string) {})
	r.pause = func(context.Context, time.Duration) error { return nil }
	must(t, r.clear(t.Context(), dir))
	if calls != 3 || exists(dir) {
		t.Errorf("calls %d, kept %v", calls, exists(dir))
	}
}

func TestApplyOverlaysInHelper(t *testing.T) {
	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	stageOverlay := func(t *testing.T, owner string, links map[string]any, tamper bool) (dir, mount string) {
		t.Helper()
		dir = t.TempDir()
		mount = filepath.Join(dir, "mount")
		must(t, os.Mkdir(mount, 0o755))
		o := filepath.Join(dir, "overlays/0")
		must(t, os.MkdirAll(filepath.Join(o, "files/usr/local/ssdtools"), 0o755))
		tool := filepath.Join(o, "files/usr/local/ssdtools/a tool")
		must(t, os.WriteFile(tool, []byte("tool\n"), 0o644))
		folder := map[string]any{"mode": "0755", "owner": owner}
		manifest, err := json.Marshal(map[string]any{
			"format": 1, "pack": "recovery", "phase": "installer",
			"files": map[string]any{"usr/local/ssdtools/a tool": map[string]any{"sha256": sum(t, tool), "mode": "0750", "owner": owner}},
			"dirs":  map[string]any{"usr": folder, "usr/local": folder, "usr/local/ssdtools": folder},
			"links": links,
		})
		must(t, errors.Join(err, os.WriteFile(filepath.Join(o, "manifest.json"), manifest, 0o644)))
		if tamper {
			must(t, os.WriteFile(tool, []byte("evil\n"), 0o644))
		}
		return dir, mount
	}

	t.Run("success", func(t *testing.T) {
		dir, mount := stageOverlay(t, me, map[string]any{"usr/local/link": map[string]any{"target": "ssdtools/a tool", "owner": me}}, false)
		var logs []string
		r := newRecovery(quiet, func(string, int64, int64) {}, func(s string) { logs = append(logs, s) })
		must(t, r.applyOverlays(t.Context(), dir, mount, 1))
		b, err := os.ReadFile(filepath.Join(mount, "usr/local/link"))
		i, e := os.Stat(filepath.Join(mount, "usr/local/ssdtools/a tool"))
		must(t, errors.Join(err, e))
		if string(b) != "tool\n" || i.Mode().Perm() != 0o750 {
			t.Errorf("%q %v", b, i.Mode())
		}
		if len(logs) != 1 || logs[0] != "the Recovery's overlays: 2 files" {
			t.Errorf("logs: %v", logs)
		}
	})

	for name, tc := range map[string]struct {
		owner  string
		links  map[string]any
		tamper bool
		want   string
	}{
		"owners cannot be set":       {owner: "0:0", want: "owners or flags were not set"},
		"a link out of the image":    {owner: me, links: map[string]any{"../../escaped": map[string]any{"target": "/etc"}}, want: "outside the Recovery"},
		"a link at the top of a Mac": {owner: me, links: map[string]any{"/private/tmp/hao-escaped": map[string]any{"target": "/etc"}}, want: "outside the Recovery"},
		"tampered overlay file":      {owner: me, tamper: true, want: "sha256"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, mount := stageOverlay(t, tc.owner, tc.links, tc.tamper)
			r := newRecovery(quiet, func(string, int64, int64) {}, func(string) {})
			err := r.applyOverlays(t.Context(), dir, mount, 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want substring %q", err, tc.want)
			}
		})
	}
}
