package register

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/producer"
)

func TestAllRegisteredProducersHaveValidStamps(t *testing.T) {
	reg := producer.NewRegistry()
	registerInto(reg)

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

	// Verify Standard C helper decisions:
	// - cache-rebuild, shader-repair, and aot are registered as KindHelper.
	// - cryptex.seal and runtime.embed remain KindInProcess.
	for _, op := range []string{producer.OpHelperCacheRebuild, producer.OpHelperShaderRepair, producer.OpHelperAOT} {
		p, ok := reg.Get(op)
		if !ok {
			t.Errorf("external helper %q is not registered", op)
			continue
		}
		if p.Spec().Kind != producer.KindHelper {
			t.Errorf("external helper %q has kind %q, want %q", op, p.Spec().Kind, producer.KindHelper)
		}
	}
	for _, op := range []string{producer.OpCryptexSeal, producer.OpRuntimeEmbed} {
		p, ok := reg.Get(op)
		if !ok {
			t.Errorf("in-process producer %q is not registered", op)
			continue
		}
		if p.Spec().Kind != producer.KindInProcess {
			t.Errorf("producer %q has kind %q, want %q (pure Go stays in process)", op, p.Spec().Kind, producer.KindInProcess)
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
		t.Fatalf("stamps_gen.go is out of date; run `go generate ./internal/register`")
	}
}
