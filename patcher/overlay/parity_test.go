package overlay_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const firmlinks = "/Library\tLibrary\n/private/var\tprivate/var\n/usr/local\tusr/local\n"

// everything is a plan with one of each thing a plan can hold, on folders as the base layers leave them. LOCK gives a
// file that is replaced the user's immutable flag, which a run that only records its flag calls cannot take off.
func everything(w *world, lock bool) {
	w.put("system", "usr/share/firmlinks", firmlinks, 0o644)
	w.put("system", "private/etc/passwd", "##\n# users\nroot:*:0:0:System Administrator:/var/root:/bin/sh\n_windowserver:*:88:88:WindowServer:/var/empty:/usr/bin/false\nroot:*:7:7:second:/:/\n", 0o644)
	w.put("system", "private/etc/group", "wheel:*:0:root\n_windowserver:*:88:\nadmin:*:80:root\n", 0o644)
	// the files the plan expects to find
	w.put("system", "usr/lib/libz.dylib", "Apple libz", 0o755)
	w.put("system", "System/Library/LaunchAgents/a.plist", "<plist/>", 0o644)
	locked := w.put("system", "usr/lib/locked.dylib", "locked", 0o444)
	if lock {
		must(w.t, unix.Chflags(locked, unix.UF_IMMUTABLE))
	}
	must(w.t, os.Symlink("nowhere", filepath.Join(w.roots["system"], "usr/lib/alias.dylib")))
	w.mkdir("data", "Library/Caches", 0o755)
	w.mkdir("data", "Library/There", 0o700)
	w.put("data", "Library/There/old", "old", 0o600)
	must(w.t, os.Symlink("old", filepath.Join(w.roots["data"], "Library/There/link")))
	w.put("data", "Library/There/waslink", "a file where a link goes", 0o644)
	w.put("esp", "EFI/OC/config.plist", "old config", 0o644)

	w.steps = []obj{
		{"name": "kernel", "stage": "oclp-hook", "mode": "hook", "reason": "its own step", "files": []any{}},
		{"name": "libraries", "stage": "oclp-hook", "mode": "overlay", "dirs": obj{}, "step": true, "files": []any{
			w.stage("system", "System/Library/LaunchAgents/a.plist", "<plist>edited</plist>", obj{"flags": []any{"restricted"},
				"base": obj{"path": "System/Library/LaunchAgents/a.plist", "sha256": sum("<plist/>"), "edited": true}}),
			w.stage("system", "usr/lib/alias.dylib", "in a link's place", nil),
			w.stage("system", "usr/lib/libz.dylib", "hao libz", obj{"mode": "0755",
				"base": obj{"path": "usr/lib/libz.dylib", "sha256": sum("Apple libz"), "edited": false}}),
			w.stage("system", "usr/lib/locked.dylib", "unlocked", obj{"mode": "0555", "flags": []any{"hidden", "nodump"}}),
			w.stage("system", "usr/lib/new/deep/one.dylib", strings.Repeat("one ", 700000), obj{"mode": "0755", "owner": "_windowserver:admin",
				"xattrs": obj{"com.apple.hao": "00ff10", "a.first": ""}}),
			w.stage("system", "usr/lib/packed.dylib", strings.Repeat("packed ", 40000), obj{"flags": []any{"compressed"}, "mtime": 1700000000}),
			w.stage("system", "usr/lib/second.dylib", "made from libz", obj{"owner": "88", "mtime": 1700000000.25,
				"base": obj{"path": "usr/lib/libz.dylib", "sha256": sum("hao libz"), "edited": true}}),
		}},
		{"name": "caches", "stage": "post", "mode": "overlay",
			"dirs": obj{
				"Library":                  obj{"mode": "0755", "owner": "root:wheel", "volume": "data"},
				"Library/Caches":           obj{"mode": "0755", "owner": "root:wheel", "volume": "data"},
				"Library/Caches/m":         obj{"mode": "0700", "owner": "248:248", "volume": "data", "mtime": 1600000000, "xattrs": obj{"com.apple.FinderInfo": "0000000000000000400000000000000000000000000000000000000000000000"}},
				"Library/Caches/n":         obj{"mode": "0711", "owner": "248:248", "volume": "data", "mtime": 1600000001},
				"Library/Caches/n/empty":   obj{"mode": "0750", "owner": "0:0", "volume": "data", "mtime": 1600000002, "flags": []any{"hidden"}},
				"Library/There":            obj{"mode": "0750", "owner": "root:admin", "volume": "data", "mtime": 1600000003, "set": true, "xattrs": obj{"hao.set": "01"}},
				"Library/There/sub":        obj{"mode": "0700", "owner": "root:wheel", "volume": "data", "mtime": 1600000004, "set": true},
				"Library/Missing/Declared": obj{"mode": "0700", "owner": "root:wheel", "volume": nil},
				"EFI":                      obj{"mode": "0755", "volume": "esp"},
			},
			"folders": []any{"Library/There", "Library/There/sub"},
			"files": []any{
				w.stage("esp", "EFI/OC/Kexts/Hao.kext/Contents/Info.plist", "<kext/>", nil),
				w.stage("esp", "EFI/OC/config.plist", "new config", nil),
				w.stage("data", "Library/Caches/m/cache", "cache", obj{"mode": "0600", "owner": "248:248", "mtime": 1700000000}),
				w.stage("data", "Library/Caches/m/undated", "undated", obj{"mode": "0666"}),
				w.stage("data", "Library/There/old", "new", obj{"mode": "0640", "mtime": 1500000000}),
				w.stage("data", "Library/There/sub/inner", "inner", nil),
				w.stage("data", "private/var/db/x/y", "y", nil),
			},
			"links": []any{
				obj{"path": "Library/There/link", "volume": "data", "target": "sub/inner", "mode": "0755", "owner": "root:wheel", "mtime": 1704067200, "pack": "base"},
				obj{"path": "Library/There/waslink", "volume": "data", "target": "/Library/There/old", "owner": "248:248", "pack": "base"},
				obj{"path": "usr/local/bin/hao", "volume": "data", "target": "../lib/hao/hao", "mode": "0755", "owner": "0:0", "mtime": 1704067200, "pack": "base"},
			},
			"preconditions": []any{
				obj{"path": "Library/There", "present": true, "why": "the base layers make it", "volume": "data"},
				obj{"path": "Library/There/never", "present": false, "why": "another recipe made it", "volume": "data"},
				obj{"path": "usr/lib/libz.dylib", "present": true, "why": "macOS has it"},
			}},
	}
}

func TestTheSameAsGoldenOverlaysPy(t *testing.T) {
	for _, fake := range []bool{false, true} {
		name := "as an ordinary account"
		if fake {
			name = "told it is root"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			py, golang := newWorld(t, filepath.Join(dir, "py"), "system", "data", "esp"), newWorld(t, filepath.Join(dir, "go"), "system", "data", "esp")
			everything(py, !fake)
			everything(golang, !fake)
			want, got := py.python(nil, fake, ""), golang.golang(nil, fake, nil)
			if want.refused != "" || got.refused != "" {
				t.Fatalf("golden-overlays.py: %q; this package: %q", want.refused, got.refused)
			}
			sameRecords(t, want.records, got.records)
			if n, onDate := sameTrees(t, py, golang, py.steps); n < 40 || onDate != 11 {
				t.Errorf("%d entries were compared, %d of them with the date the plan gives; 11 are dated", n, onDate)
			}
			if fake {
				if len(want.calls) < 20 {
					t.Errorf("golden-overlays.py made only %d owner and flag calls", len(want.calls))
				}
				sameCalls(t, want.calls, got.calls)
			}
		})
	}
}
