package overlay_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/overlay"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
)

func buildTestPack(t *testing.T, fn func(*mk.Builder)) *patch.Pack {
	t.Helper()
	b, err := mk.NewBuilder(patch.ScopeLocal)
	if err != nil {
		t.Fatal(err)
	}
	fn(b)
	packFile := filepath.Join(t.TempDir(), "patches.haop")
	f, err := os.Create(packFile)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := b.Write(f)
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(packFile)
	if err != nil {
		t.Fatal(err)
	}
	p, err := patch.Open(bytes.NewReader(raw), int64(len(raw)), sha)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstallDirectFromPackSingleAndChained(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sysDir := filepath.Join(dir, "sys")
	if err := os.MkdirAll(filepath.Join(sysDir, "System/Library/LaunchDaemons"), 0o755); err != nil {
		t.Fatal(err)
	}
	origSingle := []byte("hello world alpha\n")
	wantSingle := []byte("hello world BRAVO\n")
	origChain := []byte("value=one;flag=off\n")
	midChain := []byte("value=TWO;flag=off\n")
	wantChain := []byte("value=TWO;flag=ON!\n")

	if err := os.WriteFile(filepath.Join(sysDir, "System/Library/LaunchDaemons/a.plist"), origSingle, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "System/Library/LaunchDaemons/b.plist"), origChain, 0o644); err != nil {
		t.Fatal(err)
	}

	pk := buildTestPack(t, func(b *mk.Builder) {
		if _, err := b.Add(ctx, mk.Patch{
			Recipe: "r-single", Path: "System/Library/LaunchDaemons/a.plist", Kind: patch.KindBytes, Input: work.SHA256(origSingle),
			Sources: []mk.File{mk.Bytes(patch.InputName, origSingle)}, Target: mk.Bytes("out", wantSingle),
			Pieces: []mk.Piece{
				{Source: 0, Offset: 0, Length: 12},
				{Group: 0, Source: -1, Offset: 12, Length: 5},
				{Source: 0, Offset: 17, Length: 1},
			},
			Reasons: []mk.Reason{{ID: "c1", Text: "swap alpha"}},
			Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Add(ctx, mk.Patch{
			Recipe: "r-first", Path: "System/Library/LaunchDaemons/b.plist", Kind: patch.KindBytes, Input: work.SHA256(origChain),
			Sources: []mk.File{mk.Bytes(patch.InputName, origChain)}, Target: mk.Bytes("out", midChain),
			Pieces: []mk.Piece{
				{Source: 0, Offset: 0, Length: 6},
				{Group: 0, Source: -1, Offset: 6, Length: 3},
				{Source: 0, Offset: 9, Length: int64(len(origChain) - 9)},
			},
			Reasons: []mk.Reason{{ID: "c1", Text: "set value"}},
			Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Add(ctx, mk.Patch{
			Recipe: "r-second", Path: "System/Library/LaunchDaemons/b.plist", Kind: patch.KindBytes, Input: work.SHA256(midChain),
			Sources: []mk.File{mk.Bytes(patch.InputName, midChain)}, Target: mk.Bytes("out", wantChain),
			Pieces: []mk.Piece{
				{Source: 0, Offset: 0, Length: 15},
				{Group: 0, Source: -1, Offset: 15, Length: 3},
				{Source: 0, Offset: 18, Length: 1},
			},
			Reasons: []mk.Reason{{ID: "c2", Text: "set flag"}},
			Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
		}); err != nil {
			t.Fatal(err)
		}
	})

	planJSON := fmt.Sprintf(`{
  "format": 1,
  "steps": [{
    "name": "r-single",
    "stage": "oclp-hook",
    "mode": "overlay",
    "files": [
      {
        "path": "System/Library/LaunchDaemons/a.plist",
        "volume": "system",
        "sha256": %q,
        "mode": "0644",
        "base": {"path": "System/Library/LaunchDaemons/a.plist", "sha256": %q, "edited": true},
        "patch_recipes": ["r-single"]
      },
      {
        "path": "System/Library/LaunchDaemons/b.plist",
        "volume": "system",
        "sha256": %q,
        "mode": "0644",
        "base": {"path": "System/Library/LaunchDaemons/b.plist", "sha256": %q, "edited": true},
        "patch_recipes": ["r-first", "r-second"]
      }
    ]
  }]
}`, work.SHA256(wantSingle), work.SHA256(origSingle), work.SHA256(wantChain), work.SHA256(origChain))

	plan, err := overlay.ParsePlan([]byte(planJSON))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	sysRoot, err := os.OpenRoot(sysDir)
	if err != nil {
		t.Fatal(err)
	}
	defer sysRoot.Close()

	// Note Files is nil — proving no staged overlay-files directory is read or required!
	in := &overlay.Installer{
		Plan:    plan,
		Pack:    pk,
		Volumes: map[string]*overlay.Volume{overlay.System: {Root: sysRoot, Path: sysDir}},
	}
	rec, err := in.Install(ctx, nil, "r-single")
	if err != nil {
		t.Fatalf("Install from pack: %v", err)
	}
	if len(rec.Files) != 2 {
		t.Fatalf("installed %d files, want 2", len(rec.Files))
	}
	gotA, err := os.ReadFile(filepath.Join(sysDir, "System/Library/LaunchDaemons/a.plist"))
	if err != nil || !bytes.Equal(gotA, wantSingle) {
		t.Fatalf("a.plist = %q (err=%v), want %q", gotA, err, wantSingle)
	}
	gotB, err := os.ReadFile(filepath.Join(sysDir, "System/Library/LaunchDaemons/b.plist"))
	if err != nil || !bytes.Equal(gotB, wantChain) {
		t.Fatalf("b.plist = %q (err=%v), want %q", gotB, err, wantChain)
	}
}

func TestInstallDirectFromPackRefusesMissingPackAndBadBase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sysDir := filepath.Join(dir, "sys")
	if err := os.MkdirAll(filepath.Join(sysDir, "usr/lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	pad := bytes.Repeat([]byte("0123456789abcdef"), 8)
	orig := append([]byte("original bytes"), pad...)
	want := append([]byte("PATCHED! bytes"), pad...)
	if err := os.WriteFile(filepath.Join(sysDir, "usr/lib/test.dylib"), append([]byte("tampered bytes"), pad...), 0o644); err != nil {
		t.Fatal(err)
	}
	pk := buildTestPack(t, func(b *mk.Builder) {
		if _, err := b.Add(ctx, mk.Patch{
			Recipe: "r1", Path: "usr/lib/test.dylib", Kind: patch.KindBytes, Input: work.SHA256(orig),
			Sources: []mk.File{mk.Bytes(patch.InputName, orig)}, Target: mk.Bytes("out", want),
			Pieces: []mk.Piece{
				{Group: 0, Source: -1, Offset: 0, Length: 8},
				{Source: 0, Offset: 8, Length: int64(len(orig) - 8)},
			},
			Reasons: []mk.Reason{{ID: "c1", Text: "patch"}},
			Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
		}); err != nil {
			t.Fatal(err)
		}
	})
	planJSON := fmt.Sprintf(`{
  "format": 1,
  "steps": [{
    "name": "r1",
    "stage": "oclp-hook",
    "mode": "overlay",
    "files": [{
      "path": "usr/lib/test.dylib",
      "volume": "system",
      "sha256": %q,
      "mode": "0644",
      "base": {"path": "usr/lib/test.dylib", "sha256": %q, "edited": true},
      "patch_recipes": ["r1"]
    }]
  }]
}`, work.SHA256(want), work.SHA256(orig))
	plan, err := overlay.ParsePlan([]byte(planJSON))
	if err != nil {
		t.Fatal(err)
	}
	sysRoot, err := os.OpenRoot(sysDir)
	if err != nil {
		t.Fatal(err)
	}
	defer sysRoot.Close()

	// 1. Missing Pack must refuse.
	inNoPack := &overlay.Installer{Plan: plan, Volumes: map[string]*overlay.Volume{overlay.System: {Root: sysRoot, Path: sysDir}}}
	if _, err := inNoPack.Install(ctx, nil, "r1"); err == nil {
		t.Fatal("expected refusal when Pack is nil")
	}

	// 2. Wrong base bytes on volume must refuse without modifying the file.
	inBadBase := &overlay.Installer{Plan: plan, Pack: pk, Volumes: map[string]*overlay.Volume{overlay.System: {Root: sysRoot, Path: sysDir}}}
	if _, err := inBadBase.Install(ctx, nil, "r1"); err == nil {
		t.Fatal("expected refusal when base file on volume does not match")
	}
	still, _ := os.ReadFile(filepath.Join(sysDir, "usr/lib/test.dylib"))
	if !bytes.Equal(still, append([]byte("tampered bytes"), pad...)) {
		t.Fatalf("file was modified despite refusal: %q", still)
	}
}
