package kit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/plan/jobs"
	"github.com/lythka/hao/plan/kit/files"
)

func TestWholeList(t *testing.T) {
	for _, change := range []string{"add", "replace", "mode", "missing", "link", "escape", "write-permission", "list-mode"} {
		t.Run(change, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "share")
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(dir, "part")
			link := filepath.Join(dir, "alias")
			if err := os.WriteFile(p, []byte("first"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("part", link); err != nil {
				t.Fatal(err)
			}
			if err := files.Record(t.Context(), nil, dir); err != nil {
				t.Fatal(err)
			}
			verify := files.CheckKit(dir, true)
			if err := verify(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			var err error
			switch change {
			case "add":
				err = os.WriteFile(filepath.Join(dir, "extra"), nil, 0644)
			case "replace":
				err = os.WriteFile(p, []byte("other"), 0644)
			case "mode":
				err = os.Chmod(p, 0755)
			case "missing":
				err = os.Remove(p)
			case "write-permission":
				err = os.Chmod(p, 0666)
			case "list-mode":
				err = os.Chmod(filepath.Join(dir, files.ListName), 0666)
			case "link", "escape":
				if err = os.Remove(link); err == nil {
					target := "missing"
					if change == "escape" {
						target = "../"
					}
					err = os.Symlink(target, link)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := verify(t.Context(), nil); err == nil {
				t.Fatal("accepted", change)
			}
		})
	}
}
func TestStoppedListAndExistingDestination(t *testing.T) {
	p := t.TempDir()
	dir := filepath.Join(p, "share")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := files.Record(ctx, nil, dir); err == nil {
		t.Fatal("recorded after stop")
	}
	if _, err := os.Stat(filepath.Join(dir, files.ListName)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := files.Record(t.Context(), nil, dir); err != nil {
		t.Fatal(err)
	}
	if err := files.Record(t.Context(), nil, dir); err == nil {
		t.Fatal("replaced a list")
	}
	if left, err := os.ReadDir(p); err != nil || len(left) != 1 {
		t.Fatalf("left %v: %v", left, err)
	}
}

func TestStopAtEachStagingPhase(t *testing.T) {
	for stopAt := range 7 {
		t.Run(fmt.Sprint(stopAt), func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			m := maker{Config: Config{Out: filepath.Join(dir, "share")}, ctx: ctx}
			stages := make([]jobs.Task, 7)
			for i := range stages {
				stages[i] = jobs.Task{ID: work.StepID(fmt.Sprint(i)), CPU: 1, Run: func(context.Context, jobs.Budget) error {
					if err := os.MkdirAll(m.share, 0755); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(m.share, "kit.json"), nil, 0644); err != nil {
						return err
					}
					if i == stopAt {
						cancel()
					}
					return nil
				}}
				if i > 0 {
					stages[i].After = []jobs.PolicyEdge{{After: stages[i-1].ID, Reason: "test cancellation between stages"}}
				}
			}
			if err := m.publishSchedule(stages); !errors.Is(err, context.Canceled) {
				t.Fatalf("returned %v", err)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
				t.Fatalf("left %v: %v", left, err)
			}
		})
	}
}

func TestChecksAccessListsAlongLinks(t *testing.T) {
	dir := t.TempDir()
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b, err := exec.Command("/bin/chmod", "-N", private).CombinedOutput(); err != nil {
			t.Errorf("clearing test ACL: %v: %s", err, b)
		}
	})
	if b, err := exec.Command("/bin/chmod", "+a", "everyone deny delete", private).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	if err := files.OthersCanChange(t.Context(), filepath.Join(link, "missing"), true); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("/bin/chmod", "+a", "everyone allow add_file", private).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	if err := files.OthersCanChange(t.Context(), filepath.Join(link, "missing"), true); err == nil || !strings.Contains(err.Error(), "access list") {
		t.Fatalf("accepted writable ACL: %v", err)
	}
}

func TestInstalledInPlaceRecord(t *testing.T) {
	parent := t.TempDir()
	stage := filepath.Join(parent, "kit")
	row := filepath.Join(parent, "row")
	for _, dir := range []string{stage, row, filepath.Join(stage, "__pycache__")} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(row, "filesystem.dmg"), []byte("image"), 0644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(stage, "golden_gate_userspace")
	src, err := filepath.EvalSymlinks(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := files.RecordInstalled(t.Context(), nil, stage, row); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(stage, "__pycache__")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(row, dst); err != nil {
		t.Fatal(err)
	}
	verify := files.CheckKit(stage, true)
	if err := verify(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "filesystem.dmg"), []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verify(t.Context(), nil); err == nil {
		t.Fatal("accepted changed image")
	}
}

func TestRecordWithClonesMatchesFullRecord(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "share")
	srcDir := filepath.Join(dir, "hooks/01-first/inputs/row")
	dstDir := filepath.Join(dir, "hooks/02-second/inputs/row")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "big.dmg"), []byte("identical payload bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dstDir), 0755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/cp", "-Rpc", srcDir, dstDir).CombinedOutput(); err != nil {
		t.Fatalf("cp -Rpc: %v: %s", err, out)
	}
	clones := map[string]string{"hooks/02-second/inputs/row": "hooks/01-first/inputs/row"}
	if err := files.RecordWithClones(t.Context(), nil, dir, clones); err != nil {
		t.Fatal(err)
	}
	withClones, err := os.ReadFile(filepath.Join(dir, files.ListName))
	if err != nil {
		t.Fatal(err)
	}
	if err := files.CheckKit(dir, true)(t.Context(), nil); err != nil {
		t.Fatalf("CheckKit rejected clone-recorded list: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, files.ListName)); err != nil {
		t.Fatal(err)
	}
	if err := files.Record(t.Context(), nil, dir); err != nil {
		t.Fatal(err)
	}
	full, err := os.ReadFile(filepath.Join(dir, files.ListName))
	if err != nil {
		t.Fatal(err)
	}
	if string(withClones) != string(full) {
		t.Fatalf("RecordWithClones output differs from Record:\n%s\nvs\n%s", withClones, full)
	}
	// If a cloned file's size changes, RecordWithClones must re-hash it rather than reusing the source digest.
	if err := os.Remove(filepath.Join(dir, files.ListName)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "big.dmg"), []byte("modified payload bytes!+"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := files.RecordWithClones(t.Context(), nil, dir, clones); err != nil {
		t.Fatal(err)
	}
	if err := files.CheckKit(dir, true)(t.Context(), nil); err != nil {
		t.Fatalf("CheckKit rejected modified clone re-hash: %v", err)
	}
}

func TestLinkOrCloneTreeInodeDedupAndKDKCache(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "share")
	srcDir := filepath.Join(dir, "hooks/01-first/inputs/row")
	dstDir := filepath.Join(dir, "hooks/02-second/inputs/row")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "payload.dmg"), []byte("shared multi-gb bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := linkOrCloneTree(srcDir, dstDir); err != nil {
		t.Fatalf("linkOrCloneTree: %v", err)
	}
	if err := files.Record(t.Context(), nil, dir); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := files.CheckKit(dir, true)(t.Context(), nil); err != nil {
		t.Fatalf("CheckKit on hard-linked tree: %v", err)
	}
	// Unlinking and replacing one copy with modified bytes must still be caught by CheckKit.
	if err := os.Remove(filepath.Join(dstDir, "payload.dmg")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "payload.dmg"), []byte("tampered bytes!"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := files.CheckKit(dir, true)(t.Context(), nil); err == nil {
		t.Fatal("CheckKit accepted tampered copy after unlink+replace")
	}

	// Verify KDK APFS directory cache save + clone round-trip.
	cacheRoot := filepath.Join(t.TempDir(), "kdk-cache")
	srcKDK := filepath.Join(t.TempDir(), "src-kdk")
	if err := os.MkdirAll(filepath.Join(srcKDK, "System/Library/Extensions/Foo.kext"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcKDK, "System/Library/Extensions/Foo.kext/Info.plist"), []byte("plist"), 0644); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 64)
	saveKDKCache(cacheRoot, sha, srcKDK)
	outKDK := filepath.Join(t.TempDir(), "out-kdk")
	if err := cloneTreeAPFS(filepath.Join(cacheRoot, "kdk-"+sha, "tree"), outKDK); err != nil {
		t.Fatalf("cloneTreeAPFS: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(outKDK, "System/Library/Extensions/Foo.kext/Info.plist"))
	if err != nil || string(got) != "plist" {
		t.Fatalf("cloned KDK content = %q, %v", got, err)
	}
}
