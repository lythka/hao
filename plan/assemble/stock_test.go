package assemble

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	diskimg "github.com/lythka/hao/disk/image"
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
	for _, sp := range producer.Default().All() {
		overrideProducer(t, sp.Name, func(context.Context, producer.Request) (producer.Result, error) {
			t.Errorf("stock IPSW-only build unexpectedly invoked producer %q", sp.Name)
			return producer.Result{}, nil
		})
	}

	testAltName(t)
	c := &Config{Work: workDir, Image: imgPath, Payload: payload, VolGroup: volgroupBin, Name: "macOS"}
	w := newWorld(t, c)
	// Compare the mounted result against a separately seeded System, preserving modes and symlinks.
	source := t.TempDir()
	if err := goldenSource(source); err != nil {
		t.Fatal(err)
	}
	stockMan, err := delta.SnapshotRoot(t.Context(), delta.PartSystem, "26A428", source, delta.DefaultIgnorePrefixes)
	must(t, err)
	template, err := delta.SnapshotRoot(t.Context(), delta.PartData, "26A428", filepath.Join(source, "System/Library/Templates/Data"), delta.DefaultIgnorePrefixes)
	must(t, err)
	var audited bool
	w.before = func(call Call) error {
		if slices.Equal(call.Argv, []string{"sync"}) && !audited {
			audited = true
			auditStock(t, stockMan, template, filepath.Join(workDir, "mnt/system"), filepath.Join(workDir, "mnt/data"))
		}
		return nil
	}
	var steps []string
	err = AssemblePristine(context.Background(), PristineConfig{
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

	if !audited {
		t.Fatal("stock volumes never checked")
	}
}

func auditStock(t *testing.T, stockMan, template *delta.StockManifest, auditSys, auditData string) {
	t.Helper()
	// Audit System and Data volumes via internal/disk/image: zero Intel/Tahoe/OCLP/OpenCore leakage.
	audit, err := diskimg.VerifyStockZeroIntelLeakage(context.Background(), auditSys, auditData)
	if err != nil {
		t.Fatalf("VerifyStockZeroIntelLeakage failed: %v", err)
	}
	if audit.SystemEntries == 0 || audit.DataEntries == 0 {
		t.Fatalf("expected non-empty audited stock volumes, got %+v", audit)
	}

	led := delta.NewLedger("26A428", "", "stock-arm64")
	for stock, root := range map[*delta.StockManifest]string{stockMan: auditSys, template: auditData} {
		rep, err := diskimg.VerifyPartCheckpoint(t.Context(), stock, root, led)
		must(t, err)
		if rep.Declared.Total != 0 || rep.ActualFiles == 0 {
			t.Fatalf("unexpected stock %s checkpoint: %+v", stock.Part, rep)
		}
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
