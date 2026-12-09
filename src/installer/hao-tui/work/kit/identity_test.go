package kit

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCodeIdentityAgreesWithPython(t *testing.T) {
	for _, path := range []string{"/bin/ls", "/bin/sh", "/usr/bin/codesign"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := codeIdentity(b)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := exec.Command("python3.14", "-I", "-B", "../../../../../src/host-tools/edit-engine/src/signing.py", "identity", path).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, ref)
		}
		if fields := strings.Fields(string(ref)); len(fields) != 2 || got != fields[0] {
			t.Errorf("%s: %s vs %s", path, got, ref)
		}
	}
}
