package programs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"testing"
)

func TestReceiptsAndRuntime(t *testing.T) {
	root := func() *os.Root {
		r, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	put := func(r *os.Root, p string, b []byte) {
		if err := r.MkdirAll(path.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := r.WriteFile(p, b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	sys, h := root(), root()
	p := "usr/libexec/hao"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("launcher")))
	put(sys, p, []byte("launcher"))
	put(h, "root/"+p, []byte("launcher"))
	m, _ := json.Marshal(map[string]any{"files": map[string]string{"root/" + p: digest, "root/usr/lib/hao/aot/missing": digest}})
	put(h, "payload-manifest.json", m)
	got, err := RuntimeFiles(context.Background(), sys, h)
	if err != nil || got[p] != digest {
		t.Fatal(got, err)
	}
	put(sys, p, []byte("changed"))
	if _, err = RuntimeFiles(context.Background(), sys, h); err == nil {
		t.Fatal("accepted changed runtime file")
	}
	idPath := "usr/lib/hao/native-identities"
	id := []byte("reference inventory")
	rec, _ := json.Marshal(map[string]any{"list": idPath, "list_sha256": fmt.Sprintf("%x", sha256.Sum256(id))})
	if source := os.Getenv("HAO_TEST_ID_VIEW"); source != "" {
		var err error
		id, err = os.ReadFile(path.Join(source, idPath))
		if err != nil {
			t.Fatal(err)
		}
		rec, err = os.ReadFile(path.Join(source, core, identities+".json"))
		if err != nil {
			t.Fatal(err)
		}
	}
	put(sys, idPath, id)
	if err = sys.MkdirAll(core, 0755); err != nil {
		t.Fatal(err)
	}
	if err = Receipt(context.Background(), sys, identities, rec); err != nil {
		t.Fatal(err)
	}
	b, err := sys.ReadFile(path.Join(core, identities+".json"))
	if err != nil || string(b) != string(rec) {
		t.Fatal("inventory receipt bytes changed", err)
	}
	ccPath := core + "/ControlCenter.app/Contents/MacOS/ControlCenter"
	cc := []byte("program")
	ccHash := fmt.Sprintf("%x", sha256.Sum256(cc))
	if source := os.Getenv("HAO_TEST_CC_ORACLE"); source != "" {
		cc, err = os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		ccHash = "225a14deb36f5b9d58dff02dadc955a69b698a6f13338fd55f5ba442f0925fda"
	}
	rec, _ = json.Marshal(map[string]string{"path": ccPath, "sha256": ccHash})
	put(sys, ccPath, cc)
	if err = Receipt(context.Background(), sys, control, rec); err != nil {
		t.Fatal(err)
	}
	put(sys, ccPath, []byte("changed"))
	if err = Receipt(context.Background(), sys, control, rec); err == nil {
		t.Fatal("accepted altered program")
	}
}
