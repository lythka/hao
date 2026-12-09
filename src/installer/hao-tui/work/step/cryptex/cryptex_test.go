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
