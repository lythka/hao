package ci_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/work"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/producers/inputs/tahoe"
)

func putTahoeFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// installDonor runs tahoe.PlanInstall + diskimg.ApplyTahoePlan from a donor folder with ROWS of ROLE into a new folder.
func installDonor(t *testing.T, role string, rows []map[string]any, payload map[string]string, before func(artifact, target string), change func(m map[string]any)) (string, error) {
	t.Helper()
	dir := t.TempDir()
	artifact, target := filepath.Join(dir, "donor"), filepath.Join(dir, "volume")
	for name, text := range payload {
		putTahoeFile(t, filepath.Join(artifact, "payload", role, name), []byte(text))
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"entries": rows}
	if change != nil {
		change(m)
	}
	data, _ := json.Marshal(m)
	putTahoeFile(t, filepath.Join(artifact, "manifest.json"), data)
	if before != nil {
		before(artifact, target)
	}
	art, err := os.OpenRoot(artifact)
	if err != nil {
		t.Fatal(err)
	}
	defer art.Close()
	root, err := os.OpenRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	plan, err := tahoe.PlanInstall(art, role)
	if err != nil {
		return target, err
	}
	return target, diskimg.ApplyTahoePlan(context.Background(), nil, art, root, plan)
}

func donorFile(role, name, text string) map[string]any {
	return map[string]any{"role": role, "path": name, "kind": "file", "uid": os.Getuid(), "gid": os.Getgid(), "mode": "755",
		"flags": "0", "mtime_ns": nil, "xattrs": map[string]any{}, "sha256": work.SHA256([]byte(text))}
}

func TestDonorFilesAreCheckedWhileTheyAreInstalled(t *testing.T) {
	good := []map[string]any{donorFile("system", "usr/lib/a.dylib", "a")}
	if target, err := installDonor(t, "system", good, map[string]string{"usr/lib/a.dylib": "a"}, nil, nil); err != nil {
		t.Fatalf("a good donor: %v", err)
	} else if st, err := os.Stat(filepath.Join(target, "usr/lib/a.dylib")); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatal("the file or its mode", err)
	}
	other := donorFile("system", "usr/lib/a.dylib", "a")
	other["role"] = "extensions"
	device := donorFile("system", "usr/lib/a.dylib", "a")
	device["kind"] = "device"
	cases := map[string]struct {
		why    string
		rows   []map[string]any
		before func(artifact, target string)
		change func(m map[string]any)
	}{
		"a file that is not the manifest's": {why: "donor file differs from manifest", rows: []map[string]any{donorFile("system", "usr/lib/a.dylib", "another")}},
		"a payload file that is a link": {why: "is no plain file", rows: good, before: func(artifact, _ string) {
			p := filepath.Join(artifact, "payload/system/usr/lib/a.dylib")
			os.Remove(p)
			os.Symlink("/etc/hosts", p)
		}},
		"a path out of the volume": {why: "expected relative donor path: ../escape", rows: []map[string]any{donorFile("system", "../escape", "a")}},
		"an absolute path":         {why: "expected relative donor path: /etc/escape", rows: []map[string]any{donorFile("system", "/etc/escape", "a")}},
		"an unknown kind":          {why: "unknown donor entry kind: device", rows: []map[string]any{device}},
		"another policy":           {why: "unsupported donor replacement policy", rows: good, change: func(m map[string]any) { m["replacement_policy"] = "merge" }},
		"no entry of the role":     {why: "artifact has no requested donor role: system", rows: []map[string]any{other}},
		"a link in the volume on the way": {why: "", rows: good, before: func(_, target string) {
			// usr is a link out of the volume: nothing is written through it
			os.Symlink(t.TempDir(), filepath.Join(target, "usr"))
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			target, err := installDonor(t, "system", tc.rows, map[string]string{"usr/lib/a.dylib": "a"}, tc.before, tc.change)
			if err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("got %v, want %q", err, tc.why)
			}
			if link, lerr := os.Readlink(filepath.Join(target, "usr")); lerr == nil {
				if names, _ := os.ReadDir(link); len(names) != 0 {
					t.Fatalf("something was written outside the volume: %v", names)
				}
			}
		})
	}
}

// What a declared top entry replaces goes first, whole, also when it is locked; folders and links get their metadata.
func TestADonorReplacesWhatIsThere(t *testing.T) {
	rows := []map[string]any{
		{"role": "system", "path": "Kexts", "kind": "directory", "uid": os.Getuid(), "gid": os.Getgid(), "mode": "750", "flags": "8000",
			"mtime_ns": 1600000000123456789, "xattrs": map[string]any{"com.example.donor": "6869"}},
		donorFile("system", "Kexts/new", "new"),
		{"role": "system", "path": "Kexts/link", "kind": "symlink", "link_target": "new", "uid": os.Getuid(), "gid": os.Getgid(), "mode": "755",
			"flags": "0", "mtime_ns": nil, "xattrs": map[string]any{}},
	}
	target, err := installDonor(t, "system", rows, map[string]string{"Kexts/new": "new"}, func(_, target string) {
		locked := filepath.Join(target, "Kexts/old.kext/binary")
		putTahoeFile(t, locked, []byte("old"))
		if err := unix.Chflags(locked, unix.UF_IMMUTABLE); err != nil {
			t.Fatal(err)
		}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "Kexts/old.kext")); err == nil {
		t.Fatal("what was there is still there")
	}
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(target, "Kexts"), &st); err != nil || st.Mode&0o7777 != 0o750 || st.Flags != 0x8000 || st.Mtim.Sec != 1600000000 || st.Mtim.Nsec != 123456789 {
		t.Fatalf("Kexts: mode %o flags %x mtime %d.%d %v", st.Mode&0o7777, st.Flags, st.Mtim.Sec, st.Mtim.Nsec, err)
	}
	if v, err := unix.Getxattr(filepath.Join(target, "Kexts"), "com.example.donor", make([]byte, 2)); err != nil || v != 2 {
		t.Fatal("the attribute", v, err)
	}
	if link, err := os.Readlink(filepath.Join(target, "Kexts/link")); err != nil || link != "new" {
		t.Fatal("the link", link, err)
	}
}

// The DriverKit donor's families must all be among its files (install-driverkit).
func TestDriverKitFamiliesAreRequired(t *testing.T) {
	const role = "driverkit-cache"
	rows := []map[string]any{donorFile(role, "dyld_shared_cache_x86_64.atlas", "atlas")}
	require := func(m map[string]any) { m["required_driverkit_families"] = []string{"dyld_shared_cache_x86_64"} }
	if _, err := installDonor(t, role, rows, map[string]string{"dyld_shared_cache_x86_64.atlas": "atlas"}, nil, require); err == nil ||
		err.Error() != "required DriverKit family missing: dyld_shared_cache_x86_64" {
		t.Fatal(err)
	}
	rows = append(rows, donorFile(role, "dyld_shared_cache_x86_64", "cache"))
	target, err := installDonor(t, role, rows, map[string]string{"dyld_shared_cache_x86_64.atlas": "atlas", "dyld_shared_cache_x86_64": "cache"}, nil, require)
	if b, _ := os.ReadFile(filepath.Join(target, "dyld_shared_cache_x86_64")); err != nil || string(b) != "cache" {
		t.Fatal(err, string(b))
	}
	// another role has no such rule
	if _, err := installDonor(t, "system", []map[string]any{donorFile("system", "a", "a")}, map[string]string{"a": "a"}, nil, require); err != nil {
		t.Fatal(err)
	}
}

// FuzzTahoeInstall: a damaged manifest is refused with an error, never a fault, and nothing is written outside the volume.
func FuzzTahoeInstall(f *testing.F) {
	seed, _ := json.Marshal(map[string]any{"entries": []map[string]any{donorFile("driverkit-cache", "a", "a"),
		{"role": "driverkit-cache", "path": "d", "kind": "directory", "mode": "755", "flags": "8000", "xattrs": map[string]any{"x": "00"}}},
		"required_driverkit_families": []string{"a"}})
	f.Add(seed)
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		artifact, target, outside := filepath.Join(dir, "donor"), filepath.Join(dir, "volume/inner"), filepath.Join(dir, "volume")
		putTahoeFile(t, filepath.Join(artifact, "payload/driverkit-cache/a"), []byte("a"))
		putTahoeFile(t, filepath.Join(artifact, "manifest.json"), data)
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		art, err := os.OpenRoot(artifact)
		if err != nil {
			t.Fatal(err)
		}
		defer art.Close()
		root, err := os.OpenRoot(target)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if plan, err := tahoe.PlanInstall(art, "driverkit-cache"); err == nil {
			diskimg.ApplyTahoePlan(context.Background(), nil, art, root, plan)
		}
		if names, _ := os.ReadDir(outside); len(names) != 1 {
			t.Fatalf("something was written beside the volume: %v", names)
		}
		filepath.WalkDir(dir, func(p string, _ fs.DirEntry, _ error) error { unix.Chflags(p, 0); return nil })
	})
}
