package cryptex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"howett.net/plist"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSealConfirmsDeviceAndDetaches(t *testing.T) {
	for _, good := range []bool{true, false} {
		t.Run(fmt.Sprint(good), func(t *testing.T) {
			img := filepath.Join(t.TempDir(), "test.dmg")
			if err := os.WriteFile(img, []byte("command fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			var calls []string
			run := func(_ context.Context, tool string, args ...string) ([]byte, error) {
				calls = append(calls, filepath.Base(tool)+" "+args[0])
				entities := []any{map[string]any{"dev-entry": "/dev/disk81"}, map[string]any{"dev-entry": "/dev/disk82s1", "content-hint": "41504653-x"}}
				d := map[string]any{"system-entities": entities, "image-path": img}
				switch {
				case args[0] == "attach":
					return plist.Marshal(d, plist.XMLFormat)
				case args[0] == "detach":
					return nil, nil
				case filepath.Base(tool) == "hdiutil":
					return plist.Marshal(map[string]any{"images": []any{d}}, plist.XMLFormat)
				case filepath.Base(tool) == "diskutil":
					return plist.Marshal(map[string]any{"Sealed": good}, plist.XMLFormat)
				case args[0] == "/dev/disk82s1":
					return []byte("created\nRoot hash ABCD\n"), nil
				}
				return nil, errors.New("unexpected command")
			}
			line, err := seal(context.Background(), img, run)
			if good != (err == nil) || good && line != "Root hash ABCD" || calls[len(calls)-1] != "hdiutil detach" {
				t.Fatal(line, err, calls)
			}
		})
	}
}

func TestCacheManifestPython(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b := make([]byte, 104)
	copy(b, "dyld_v1  x86_64")
	for i := range 16 {
		b[88+i] = byte(i)
	}
	if err = r.WriteFile(prefix, b, 0644); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(map[string]any{"files": map[string]string{prefix: fmt.Sprintf("%x", sha256.Sum256(b))}, "cache_uuid": "00010203-0405-0607-0809-0a0b0c0d0e0f"})
	goBytes, err := CacheManifest(context.Background(), r, spec)
	if err != nil {
		t.Fatal(err)
	}
	const py = `import json, sys, pathlib
r=pathlib.Path(sys.argv[1]).resolve()
for d in ('tools/hao/src','src/host-tools/edit-engine/src','patches/golden-gate-shared-cache-install/src'):
 sys.path.insert(0,str(r / d))
import rebuild
print(json.dumps(rebuild.installed_manifest(pathlib.Path(sys.argv[2]),json.loads(sys.argv[3]))))`
	cmd := exec.Command("python3", "-I", "-B", "-c", py, "../../../../../..", r.Name(), string(spec))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v %s", err, out)
	}
	var got, want any
	if err = json.Unmarshal(goBytes, &got); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(string(goBytes), string(out))
	}
	if err = r.WriteFile(prefix+".extra", []byte("extra"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = CacheManifest(context.Background(), r, spec); err == nil {
		t.Fatal("accepted unpinned file")
	}
}

func TestInstallOnDirectory(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const dir = "id/cryptex1/current"
	if err = r.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{".golden-gate-os.dmg": "new OS", ".golden-gate-app.dmg": "new app", "os.dmg": "old", "app.dmg": "old", "os.clone.dmg": "old"} {
		if err = r.WriteFile(dir+"/"+p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// These are plain text fixtures. Simulate the clone so the test needs no volume operation.
	run := func(_ context.Context, cmd string, args ...string) ([]byte, error) {
		switch cmd {
		case "/usr/bin/chflags":
			return nil, nil
		case "/bin/cp":
			b, e := os.ReadFile(args[1])
			if e != nil {
				return nil, e
			}
			return nil, os.WriteFile(args[2], b, 0600)
		}
		return nil, errors.New("unexpected command")
	}
	if _, err = install(context.Background(), r, "id", "userspace", run); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{"os.dmg": "new OS", "os.clone.dmg": "new OS", "app.dmg": "new app"} {
		b, err := r.ReadFile(dir + "/" + p)
		if err != nil || string(b) != body {
			t.Fatal(p, err)
		}
	}
	link, err := r.Readlink("Cryptexes/Rosetta/System/Library/dyld")
	if err != nil || link != "../../../OS/System/Library/dyld" {
		t.Fatal(link, err)
	}
}

func TestCopiedCryptexContents(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	for _, p := range []string{"bin", ".Trashes"} {
		if err := os.Mkdir(filepath.Join(source, p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for p, s := range map[string]string{"bin/command": "executable", ".Trashes/junk": "skip"} {
		if err := os.WriteFile(filepath.Join(source, p), []byte(s), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(source, "bin/command"), os.ModeSetuid|0555); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bin/command", filepath.Join(source, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(target, ".Trashes"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, ".Trashes", "own"), []byte("own"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(context.Background(), source, target, apple); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(target, "bin/command")); err != nil || st.Mode()&os.ModeSetuid == 0 {
		t.Fatal("set-ID mode lost", err)
	}
	if link, err := os.Readlink(filepath.Join(target, "alias")); err != nil || link != "bin/command" {
		t.Fatal("symlink changed", link, err)
	}
	if _, err := os.Stat(filepath.Join(target, ".Trashes", "own")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, ".Trashes", "junk")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("copied APFS folder contents")
	}
}
