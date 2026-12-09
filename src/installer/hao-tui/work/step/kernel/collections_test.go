package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestActualCollection(t *testing.T) {
	dir := os.Getenv("HAO_TEST_KC_DIR")
	if dir == "" {
		t.Skip("real collections not supplied")
	}
	for _, name := range []string{names[0], names[2]} {
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			ids, err := Members(f)
			if err != nil {
				t.Fatal(err)
			}
			b, err := exec.Command("python3", "-I", "../../../../../../patches/darwin27-kernel/src/members.py", f.Name()).Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != strings.Join(ids, "\n")+"\n" {
				t.Fatal("collection members differ from Python")
			}
			if name == names[0] {
				ids = slices.DeleteFunc(ids, func(s string) bool { return s == "com.apple.kernel" })
				want, err := os.ReadFile(filepath.Join(dir, names[1]))
				if err != nil {
					t.Fatal(err)
				}
				if string(want) != strings.Join(ids, "\n")+"\n" {
					t.Fatal("recorded BootKC elides differ")
				}
			}
			t.Logf("%d members", len(ids))
		})
	}
}

func TestPrelinked(t *testing.T) {
	root := func() *os.Root {
		r, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	sys, pre, h := root(), root(), root()
	put := func(r *os.Root, p string, b []byte) {
		if err := r.MkdirAll(path.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := r.WriteFile(p, b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	put(h, "inputs/darwin27_kernel", []byte("kernel"))
	put(sys, kernelPath, []byte("kernel"))
	k, _ := digest(t.Context(), h, "inputs/darwin27_kernel")
	files := map[string]string{}
	for _, n := range names {
		put(h, "prelinked/"+n, []byte(n))
		files[n], _ = digest(t.Context(), h, "prelinked/"+n)
	}
	manifest, _ := json.Marshal(map[string]any{"kernel_sha256": k, "files": files})
	put(h, "prelinked/prelinked.json", manifest)
	if err := Link(context.Background(), sys, pre, h, "group", nil); err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		b, err := sys.ReadFile(path.Join(collections, n))
		if err != nil || !bytes.Equal(b, []byte(n)) {
			t.Fatal(n, err)
		}
		if i < 2 {
			b, err = pre.ReadFile(path.Join("group/boot", collections, n))
			if err != nil || string(b) != n {
				t.Fatal(n, err)
			}
		}
	}
	put(h, "prelinked/"+names[0], []byte("wrong"))
	if err := Link(context.Background(), sys, pre, h, "group", nil); err == nil {
		t.Fatal("accepted mismatched collection")
	}
}

func TestNeedsTahoeBuilder(t *testing.T) {
	if got := parseDarwinMajor("27.2.0"); got != 27 {
		t.Fatalf("parseDarwinMajor(27.2.0) = %d", got)
	}
	if got := parseDarwinMajor("25.7.0"); got != 25 {
		t.Fatalf("parseDarwinMajor(25.7.0) = %d", got)
	}
	if got := parseDarwinMajor(""); got != 0 {
		t.Fatalf("parseDarwinMajor(\"\") = %d", got)
	}
	cases := []struct {
		arch  string
		major int
		want  bool
	}{
		{"amd64", 25, true},
		{"amd64", 27, true},
		{"arm64", 25, false}, // Tahoe builder VM links x86_64 natively
		{"arm64", 26, true},  // macOS 27+ drops x86_64 from host builder
		{"arm64", 27, true},
	}
	for _, c := range cases {
		if got := needsTahoeBuilder(c.arch, c.major); got != c.want {
			t.Errorf("needsTahoeBuilder(%q, %d) = %v, want %v", c.arch, c.major, got, c.want)
		}
	}
}
