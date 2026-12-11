package kit

import (
	"os"
	"testing"
)

func TestCodeIdentityDeterministicAndDistinct(t *testing.T) {
	seen := map[string]string{}
	for _, path := range []string{"/bin/ls", "/bin/sh", "/usr/bin/codesign"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := codeIdentity(b)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 64 {
			t.Fatalf("%s: expected 64-hex code identity, got %q", path, got)
		}
		got2, err := codeIdentity(b)
		if err != nil || got2 != got {
			t.Fatalf("%s: non-deterministic identity: %q vs %q (%v)", path, got, got2, err)
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("%s and %s produced identical code identity %s", prev, path, got)
		}
		seen[got] = path
	}
}
