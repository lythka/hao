package schema3

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/engine/delta"
)

func TestApplyToRootRefusesSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	outside := t.TempDir()
	root := t.TempDir()

	// Symlink parent pointing outside root must be refused.
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	p := &Patch{
		Schema:  SchemaVersion,
		ID:      "test-symlink-escape",
		Version: 1,
		Summary: "refuses symlink traversal",
		Status:  delta.StatusTested,
		Pack:    "base",
		Stage:   StageOCLPHook,
		Requires: Requires{
			OS:       Constraint{Any: true},
			Donor:    Constraint{Any: true},
			CPU:      Constraint{Any: true},
			GPU:      Constraint{Any: true},
			Firmware: Constraint{Any: true},
		},
		Install: []InstallItem{
			{
				To:     "escape/pwned.txt",
				From:   "file:payload.txt",
				Mode:   "0644",
				Origin: Origin{Kind: "hao", Name: "test"},
				Reason: "test",
			},
		},
	}
	src := MapSource{"file:payload.txt": []byte("nope")}
	if _, err := ApplyToRoot(ctx, p, root, src, nil, nil); err == nil {
		t.Fatal("expected symlink parent traversal to fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); !os.IsNotExist(err) {
		t.Fatal("file escaped root through symlink!")
	}

	// Symlink leaf must also be refused.
	if err := os.MkdirAll(filepath.Join(root, "usr/lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "target.txt"), filepath.Join(root, "usr/lib/leaf.txt")); err != nil {
		t.Fatal(err)
	}
	p.Install[0].To = "usr/lib/leaf.txt"
	if _, err := ApplyToRoot(ctx, p, root, src, nil, nil); err == nil {
		t.Fatal("expected symlink leaf overwrite to fail")
	}
}

func TestApplyToRootUserFlagsAndReplaceLocked(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	notSet := map[string][]string{}

	p := &Patch{
		Schema:  SchemaVersion,
		ID:      "test-flags",
		Version: 1,
		Summary: "tests uchg user flag and clearing on replace",
		Status:  delta.StatusTested,
		Pack:    "base",
		Stage:   StageOCLPHook,
		Requires: Requires{
			OS:       Constraint{Any: true},
			Donor:    Constraint{Any: true},
			CPU:      Constraint{Any: true},
			GPU:      Constraint{Any: true},
			Firmware: Constraint{Any: true},
		},
		Install: []InstallItem{
			{
				To:     "usr/local/bin/tool",
				From:   "file:tool",
				Mode:   "0755",
				Owner:  "root:wheel",
				Flags:  []string{"uchg", "restricted"},
				Origin: Origin{Kind: "hao", Name: "tool"},
				Reason: "install locked tool",
			},
		},
	}
	src := MapSource{"file:tool": []byte("v1")}
	opts := &ApplyOptions{Privileged: false, NotSet: notSet}
	if _, err := ApplyToRootWithOptions(ctx, p, root, src, nil, nil, opts); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	// Verify uchg was set on macOS and restricted/uid/gid were recorded in NotSet when unprivileged.
	target := filepath.Join(root, "usr/local/bin/tool")
	var st unix.Stat_t
	if err := unix.Lstat(target, &st); err != nil {
		t.Fatal(err)
	}
	defer unix.Chflags(target, 0) // allow TempDir cleanup
	if st.Flags&flagUchg == 0 {
		t.Fatalf("expected uchg flag set, got flags=0x%x", st.Flags)
	}
	if st.Mode&0o777 != 0o755 {
		t.Fatalf("expected mode 0755, got %#o", st.Mode&0o777)
	}
	if len(notSet["usr/local/bin/tool"]) == 0 {
		t.Fatalf("expected unprivileged restricted/owner recorded in NotSet")
	}

	// Second apply must clear uchg and atomically replace the file with v2.
	src["file:tool"] = []byte("v2-updated")
	p.Install[0].Flags = nil
	if _, err := ApplyToRootWithOptions(ctx, p, root, src, nil, nil, opts); err != nil {
		t.Fatalf("replace uchg-locked file: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "v2-updated" {
		t.Fatalf("got %q err=%v, want v2-updated", got, err)
	}
}

func TestKitSourceResolve(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "patches/system/files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "patches/system/files/a.plist"), []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	artDir := t.TempDir()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	memberData := []byte("shader-bytes")
	if err := tw.WriteHeader(&tar.Header{Name: "./Library/Metal/foo.data", Mode: 0o644, Size: int64(len(memberData))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(memberData); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artDir, "data.tar"), tarBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	singleArt := filepath.Join(t.TempDir(), "libshim.dylib")
	if err := os.WriteFile(singleArt, []byte("dylib-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	ks := &KitSource{
		RepoRoot: repo,
		Artifacts: map[string]string{
			"shaders": artDir,
			"shim":    singleArt,
		},
	}

	b, err := ks.Resolve("file:patches/system/files/a.plist")
	if err != nil || string(b) != "<plist/>" {
		t.Fatalf("file resolve: %q err=%v", b, err)
	}
	b, err = ks.Resolve("artifact:shim")
	if err != nil || string(b) != "dylib-bytes" {
		t.Fatalf("single artifact resolve: %q err=%v", b, err)
	}
	b, err = ks.Resolve("artifact:shaders/data.tar!Library/Metal/foo.data")
	if err != nil || string(b) != "shader-bytes" {
		t.Fatalf("tar member resolve: %q err=%v", b, err)
	}
	if _, err := ks.Resolve("file:../../etc/passwd"); err == nil {
		t.Fatal("expected traversal to fail")
	}
}

func TestPlanFileRoundTripAndTamperDetection(t *testing.T) {
	p := &Patch{
		Schema:  SchemaVersion,
		ID:      "plan-roundtrip",
		Version: 1,
		Summary: "roundtrip test",
		Status:  delta.StatusTested,
		Pack:    "base",
		Stage:   StageOCLPHook,
		Requires: Requires{
			OS:       Constraint{Any: true},
			Donor:    Constraint{Any: true},
			CPU:      Constraint{Any: true},
			GPU:      Constraint{Any: true},
			Firmware: Constraint{Any: true},
		},
		Mkdir: []MkdirItem{{Path: "usr/lib/hao", Mode: "0755", Reason: "dir"}},
	}
	plan, err := Plan([]*Patch{p}, TargetEnv{OS: "26B131", Donor: "25G342"}, SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	planFile := filepath.Join(t.TempDir(), "schema3-plan.json")
	if err := WritePlanFile(planFile, plan); err != nil {
		t.Fatal(err)
	}
	loaded, err := ReadPlanFile(planFile)
	if err != nil {
		t.Fatalf("ReadPlanFile: %v", err)
	}
	if loaded.Digest != plan.Digest || len(loaded.Selected) != 1 {
		t.Fatalf("mismatch after reload: %+v", loaded)
	}

	// Tamper with the plan file and ensure ReadPlanFile refuses it.
	raw, _ := os.ReadFile(planFile)
	tampered := strings.Replace(string(raw), "usr/lib/hao", "usr/lib/evil", 1)
	if err := os.WriteFile(planFile, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPlanFile(planFile); err == nil {
		t.Fatal("expected tampered schema3 plan to fail digest verification")
	}
}
