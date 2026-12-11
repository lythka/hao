package assemble

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/delta"
	"github.com/lythka/hao/internal/core/producer"
	diskimg "github.com/lythka/hao/internal/disk/image"
)

// TestStockIPSWOnlyBuild validates the Standard A3 done criterion:
// a plain arm64 stock IPSW-only build (System + Data template + firmlinks, zero Tahoe donors,
// zero Intel kexts, zero OCLP hardware overlay, zero OpenCore ESP, zero producer invocations)
// succeeds end-to-end through plan (assemble) + disk (internal/disk/image + internal/disk/vol)
// and proves zero Intel/Tahoe/OCLP leakage.
func TestStockIPSWOnlyBuild(t *testing.T) {
	dir := t.TempDir()
	payload := filepath.Join(dir, "payload")
	if err := os.MkdirAll(payload, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, "filesystem.dmg"), []byte("stock-arm64-dmg"), 0o644); err != nil {
		t.Fatal(err)
	}
	volgroupBin := "/staged/volgroup"
	workDir := filepath.Join(dir, "work")
	imgPath := filepath.Join(dir, "stock-arm64.img")

	// Trap every registered producer during AssemblePristine to prove a stock IPSW-only build
	// invokes ZERO Intel/Tahoe/OCLP/OpenCore/cryptex/runtime producers.
	saved := producer.Default().Clone()
	for _, sp := range saved.All() {
		name := sp.Name
		producer.Default().RegisterOrReplace(producer.NewFunc(sp, func(context.Context, producer.Request) (producer.Result, error) {
			t.Errorf("stock IPSW-only build unexpectedly invoked producer %q", name)
			return producer.Result{}, nil
		}))
	}
	t.Cleanup(func() {
		for _, sp := range saved.All() {
			if orig, ok := saved.Get(sp.Name); ok {
				producer.Default().RegisterOrReplace(orig)
			}
		}
	})

	testAltName(t)
	c := &Config{Work: workDir, Image: imgPath, Payload: payload, VolGroup: volgroupBin, Name: "macOS"}
	w := newWorld(t, c)
	// Capture mounted system and data trees right before unmount so we can audit them through disk/image.
	auditSys := filepath.Join(dir, "audit-system")
	auditData := filepath.Join(dir, "audit-data")
	var audited bool
	w.before = func(call Call) error {
		if len(call.Argv) == 1 && call.Argv[0] == "sync" && !audited {
			audited = true
			if err := copyPlainTree(filepath.Join(workDir, "mnt/system"), auditSys); err != nil {
				return err
			}
			if err := copyPlainTree(filepath.Join(workDir, "mnt/data"), auditData); err != nil {
				return err
			}
		}
		return nil
	}

	var steps []string
	err := AssemblePristine(context.Background(), PristineConfig{
		Payload:  payload,
		VolGroup: volgroupBin,
		Image:    imgPath,
		Work:     workDir,
		Name:     "macOS",
		Size:     80 << 30,
		Runner:   answering{w},
		enter:    func(mount, _ string) (*os.Root, error) { return os.OpenRoot(mount) },
		Say: func(line string) {
			if rest, ok := strings.CutPrefix(line, "step: "); ok {
				steps = append(steps, rest)
			}
		},
	})
	if err != nil {
		t.Fatalf("AssemblePristine (stock IPSW-only): %v", err)
	}

	wantSteps := []string{"layout", "golden-system", "group-volumes", "golden-data"}
	if !slices.Equal(steps, wantSteps) {
		t.Fatalf("steps = %v, want %v", steps, wantSteps)
	}

	// Verify deferred firmlinks were recorded for the stock System/Data pair.
	flBytes, err := os.ReadFile(filepath.Join(workDir, firmlinksFile))
	if err != nil {
		t.Fatalf("read firmlinks.txt: %v", err)
	}
	if !strings.Contains(string(flBytes), "/Library\tLibrary\n") || !strings.Contains(string(flBytes), "/private\tprivate\n") {
		t.Fatalf("unexpected firmlinks.txt:\n%s", flBytes)
	}

	// Verify Data template files landed on Data.
	if _, err := os.Stat(filepath.Join(auditData, "Library/golden-data")); err != nil {
		t.Fatalf("Data template file missing on stock Data volume: %v", err)
	}

	// Audit System and Data volumes via internal/disk/image: zero Intel/Tahoe/OCLP/OpenCore leakage.
	audit, err := diskimg.VerifyStockZeroIntelLeakage(context.Background(), auditSys, auditData)
	if err != nil {
		t.Fatalf("VerifyStockZeroIntelLeakage failed: %v", err)
	}
	if audit.SystemEntries == 0 || audit.DataEntries == 0 {
		t.Fatalf("expected non-empty audited stock volumes, got %+v", audit)
	}

	// Verify zero unexplained diffs from pristine stock on the System volume via internal/disk/image.
	stockMan, err := delta.SnapshotRoot(context.Background(), delta.PartSystem, "26A428", auditSys, delta.DefaultIgnorePrefixes)
	if err != nil {
		t.Fatalf("SnapshotRoot: %v", err)
	}
	led := delta.NewLedger("26A428", "", "stock-arm64")
	rep, err := diskimg.VerifyPartCheckpoint(context.Background(), stockMan, auditSys, led)
	if err != nil {
		t.Fatalf("VerifyPartCheckpoint: %v", err)
	}
	if len(rep.Findings) != 0 || rep.Declared.Added != 0 || rep.Declared.Modified != 0 || rep.Declared.Removed != 0 {
		t.Fatalf("expected 0 diffs on stock System volume, got %+v", rep)
	}

	// Verify read-only artifact.View over the stock System volume via internal/disk/image.
	view, err := diskimg.OpenReadOnlyView("system", auditSys)
	if err != nil {
		t.Fatalf("OpenReadOnlyView: %v", err)
	}
	defer view.Close()
	if data, err := view.ReadFile("System/Library/Extensions/GoldenArm.kext/Contents/Info.plist"); err != nil || string(data) != "Golden ARM extension" {
		t.Fatalf("read stock arm64 kext via DirView: %q, %v", data, err)
	}
}

func copyPlainTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}
