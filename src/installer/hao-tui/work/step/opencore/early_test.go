package opencore

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"howett.net/plist"
)

func TestEarlyKextsPythonControl(t *testing.T) {
	kc := os.Getenv("HAO_TEST_KC_DIR")
	source := os.Getenv("HAO_TEST_OC_CONFIG")
	if kc == "" || source == "" {
		t.Skip("real collections and EFI required")
	}
	sys, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	for _, dir := range []string{"System/Library/KernelCollections", "System/Library/Extensions"} {
		if err = sys.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"BootKernelExtensions.kc", "SystemKernelExtensions.kc"} {
		if err = exec.Command("cp", "-c", filepath.Join(kc, name), filepath.Join(sys.Name(), "System/Library/KernelCollections", name)).Run(); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Kernel struct {
			Add []struct {
				Enabled    bool
				BundlePath string
			}
		}
	}
	if _, err = plist.Unmarshal(cfg, &config); err != nil {
		t.Fatal(err)
	}
	esp := func() *os.Root {
		r, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		for _, entry := range config.Kernel.Add {
			if !entry.Enabled {
				continue
			}
			p := filepath.Join("Kexts", entry.BundlePath)
			var b []byte
			var rel string
			for _, name := range []string{"Contents/Info.plist", "Info.plist"} {
				rel = filepath.Join(p, name)
				b, err = os.ReadFile(filepath.Join(filepath.Dir(source), rel))
				if err == nil {
					break
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.Join("EFI/OC", rel)
			if err = r.MkdirAll(filepath.Dir(rel), 0755); err != nil {
				t.Fatal(err)
			}
			if err = r.WriteFile(rel, b, 0644); err != nil {
				t.Fatal(err)
			}
		}
		if err = r.WriteFile(Config, cfg, 0644); err != nil {
			t.Fatal(err)
		}
		return r
	}
	target, control := esp(), esp()
	recipe := "../../../../../../patches/opencore-mbp92/src"
	rootPath := filepath.Join(recipe, "early-kexts.txt")
	roots, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	// Include one absent driver to check the copy path in addition to the real already-linked roots.
	roots = append(roots, []byte("\nhao.test.Driver\n")...)
	rootPath = filepath.Join(t.TempDir(), "roots")
	if err = os.WriteFile(rootPath, roots, 0644); err != nil {
		t.Fatal(err)
	}
	dir := "System/Library/Extensions/Fixture.kext/Contents"
	if err = sys.MkdirAll(dir+"/MacOS", 0755); err != nil {
		t.Fatal(err)
	}
	if err = sys.WriteFile(dir+"/Info.plist", []byte(`<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>hao.test.Driver</string><key>CFBundleExecutable</key><string>Fixture</string><key>CFBundleVersion</key><string>1</string></dict></plist>`), 0644); err != nil {
		t.Fatal(err)
	}
	if err = sys.WriteFile(dir+"/MacOS/Fixture", []byte("driver"), 0644); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("python3", "-I", filepath.Join(recipe, "early_kexts.py"), sys.Name(), control.Name(), rootPath).CombinedOutput(); err != nil {
		t.Fatalf("python: %v %s", err, b)
	}
	if err = EarlyKexts(sys, target, roots); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{Config, "EFI/OC/Kexts/Fixture.kext/Contents/MacOS/Fixture", "EFI/OC/Kexts/Fixture.kext/Contents/Info.plist"} {
		a, err := control.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b, err := target.ReadFile(p)
		if err != nil || !bytes.Equal(a, b) {
			t.Fatal(p, err)
		}
	}
	if tool := os.Getenv("HAO_TEST_OCVALIDATE"); tool != "" {
		if b, err := exec.Command(tool, filepath.Join(target.Name(), Config)).CombinedOutput(); err != nil {
			t.Fatalf("ocvalidate: %v %s", err, b)
		}
	}
}
