package register

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/internal/core/producer"
)

func TestAllRegisteredProducersHaveValidStamps(t *testing.T) {
	reg := producer.NewRegistry()
	RegisterAll(reg)

	specs := reg.All()
	if len(specs) < 30 {
		t.Fatalf("expected at least 30 registered producers, got %d", len(specs))
	}
	for _, sp := range specs {
		if sp.Kind != producer.KindInProcess {
			continue
		}
		if sp.Package == "" {
			t.Errorf("in-process producer %q has empty Package", sp.Name)
			continue
		}
		dig, ok := reg.Identity(sp.Name)
		if !ok || !dig.Valid() {
			t.Errorf("in-process producer %q (pkg %s) missing valid build-time stamp", sp.Name, sp.Package)
		}
	}
}

func TestProducerStampsCurrent(t *testing.T) {
	want, err := os.ReadFile("stamps_gen.go")
	if err != nil {
		t.Fatalf("read stamps_gen.go: %v", err)
	}
	tmp := filepath.Join(t.TempDir(), "stamps_gen.go")
	cmd := exec.Command("go", "run", "../genstamp", "-out", tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("genstamp failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatalf("read generated stamps: %v", err)
	}
	if !bytes.Equal(want, got) {
		t.Fatalf("stamps_gen.go is out of date; run `go generate ./internal/producers/register`")
	}
}
