package trust

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDefinitionsIndex(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "source")
	write := func(body string) {
		t.Helper()
		raw := fmt.Sprintf("hao-defs 1 build=26B131 version=3\nsha256 %x\n%s", sha256.Sum256([]byte(body)), body)
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	makeIndex := func(out, current string) ([]string, error) {
		return WriteDefinitionsIndex(root, filepath.Join(root, out), []string{file}, current, "https://example.org/defs")
	}
	files, err := makeIndex("first", "")
	if err != nil || len(files) != 1 || files[0] != "26B131-3.haodefs" {
		t.Fatalf("publish: %v %v", files, err)
	}
	index := filepath.Join(root, "first", "definitions.json")
	if files, err := makeIndex("same", index); err != nil || len(files) != 0 {
		t.Fatalf("unchanged: %v %v", files, err)
	}
	write("different")
	if _, err := makeIndex("changed", index); err == nil {
		t.Fatal("reused an existing version for new bytes")
	}
	write("first")
	if err := os.WriteFile(index+".sig", []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := makeIndex("untrusted", index); err == nil {
		t.Fatal("ignored signature")
	}
}
