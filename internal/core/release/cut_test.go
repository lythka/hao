package release

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateClosureCatchesMissingAndNonDeliverable(t *testing.T) {
	rows := []*InputRow{
		{Schema: 1, Name: "volgroup", Class: ClassOurs, Bundle: BundleCLI, Reason: "tool"},
		{Schema: 1, Name: "kdk", Class: ClassDownload, Reason: "apple"},
		{Schema: 1, Name: "bad_pending", Class: ClassPending, Reason: "wip"},
	}
	bad := ValidateClosure([]string{"volgroup", "kdk", "efi_record", "bad_pending"}, rows)
	if len(bad) != 2 {
		t.Fatalf("expected 2 closure problems, got %v", bad)
	}
	joined := strings.Join(bad, "; ")
	if !strings.Contains(joined, "efi_record") || !strings.Contains(joined, "bad_pending") {
		t.Errorf("unexpected problems: %s", joined)
	}
}

func TestCutStagesAndVerifiesDeterministicBundles(t *testing.T) {
	top := t.TempDir()
	inputsDir := filepath.Join(top, "release", "inputs")
	storeDir := filepath.Join(top, "store", "artifacts", "volgroup-1")
	if err := os.MkdirAll(inputsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storeDir, "volgroup"), []byte("macho-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storeDir, "build.json"), []byte(`{"dirty":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRow := func(r InputRow) {
		raw, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inputsDir, r.Name+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRow(InputRow{
		Schema: 1, Name: "volgroup", Class: ClassOurs, Bundle: BundleCLI, Reason: "volgroup helper",
		Pins: map[string]Pin{"common": {Path: "store/artifacts/volgroup-1", SHA256: strings.Repeat("a", 64)}},
	})
	writeRow(InputRow{
		Schema: 1, Name: "kdk", Class: ClassDownload, Reason: "KDK",
		Pins: map[string]Pin{"25G342": {SHA256: strings.Repeat("b", 64)}},
	})

	stageDir := filepath.Join(t.TempDir(), "stage")
	res, err := Cut(context.Background(), CutOptions{
		Top:          top,
		Tag:          "v0.2.0-alpha.1",
		Commit:       strings.Repeat("c", 40),
		RequiredRows: []string{"volgroup", "kdk"},
		StageDir:     stageDir,
	})
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	if res.RequiredRows != 2 || len(res.MissingFiles) != 0 {
		t.Fatalf("unexpected cut result: %+v", res)
	}
	sums, err := os.ReadFile(filepath.Join(stageDir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifySHA256SUMS(stageDir, sums); err != nil {
		t.Fatalf("VerifySHA256SUMS: %v", err)
	}
}
