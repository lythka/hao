package opencore

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

func TestLiveText(t *testing.T) {
	src := os.Getenv("HAO_TEST_OC_CONFIG")
	var cfg []byte
	var err error
	if src != "" {
		cfg, err = os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		cfg = []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>NVRAM</key><dict><key>Add</key><dict><key>` + vendor + `</key><dict><key>revblock</key><string>media,asset</string></dict><key>` + apple + `</key><dict><key>boot-args</key><string>one revblock=media two</string></dict></dict></dict></dict></plist>`)
	}
	sys, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	esp, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()
	if err = sys.MkdirAll("usr/lib/hao-live-text", 0755); err != nil {
		t.Fatal(err)
	}
	if err = esp.MkdirAll("EFI/OC", 0755); err != nil {
		t.Fatal(err)
	}
	lib := []byte("test-library")
	manifest := fmt.Sprintf(`{"unit":"src/metal/live-text","compiler_mode":"shared","install_root":%q,"load_paths":[%q],"files":{"LiveText.dylib":"%x"}}`, runtimeRoot, umbrella, sha256.Sum256(lib))
	for p, b := range map[string][]byte{"usr/lib/hao-live-text/build.json": []byte(manifest), "usr/lib/hao-live-text/LiveText.dylib": lib, "usr/lib/libHaoMetalShim.dylib": []byte(umbrella + "\x00")} {
		if err = sys.WriteFile(p, b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err = esp.WriteFile(Config, cfg, 0644); err != nil {
		t.Fatal(err)
	}
	var liveTextProd producer.Producer
	for _, p := range Producers(nil) {
		if p.Spec().Name == producer.OpOpenCoreLiveText {
			liveTextProd = p
		}
	}
	stage := t.TempDir()
	if _, err = liveTextProd.Run(t.Context(), producer.Request{
		Views: map[string]artifact.View{
			"system": artifact.WrapRoot("system", sys),
			"esp":    artifact.WrapRoot("esp", esp),
		},
		StageDir: stage,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(stage, Config))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte("LiveText.dylib")) && !bytes.Contains(got, []byte("boot-args")) {
		t.Fatalf("unexpected LiveText config:\n%s", string(got))
	}
	if tool := os.Getenv("HAO_TEST_OCVALIDATE"); tool != "" {
		if b, err := exec.Command(tool, filepath.Join(stage, Config)).CombinedOutput(); err != nil {
			t.Fatalf("ocvalidate: %v: %s", err, b)
		}
	}
	if err = sys.WriteFile("usr/lib/hao-live-text/LiveText.dylib", []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = liveTextProd.Run(t.Context(), producer.Request{
		Views: map[string]artifact.View{
			"system": artifact.WrapRoot("system", sys),
			"esp":    artifact.WrapRoot("esp", esp),
		},
		StageDir: t.TempDir(),
	}); err == nil {
		t.Fatal("accepted altered runtime")
	}
}
