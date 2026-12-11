package files

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHasACLDetectsMacOSACL(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hasACL(plain) {
		t.Fatalf("expected plain file %s to have no ACL", plain)
	}
	t.Cleanup(func() {
		_ = exec.Command("/bin/chmod", "-N", plain).Run()
	})
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read", plain).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a: %v: %s", err, out)
	}
	if !hasACL(plain) {
		t.Fatalf("expected file with read ACL to report hasACL=true")
	}
	// Read-only ACL must still be allowed by OthersCanChange.
	if err := OthersCanChange(t.Context(), plain, true); err != nil {
		t.Fatalf("read-only ACL rejected: %v", err)
	}
	// Writable ACL must still be caught and rejected via /bin/ls.
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow write", plain).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a write: %v: %s", err, out)
	}
	if err := OthersCanChange(t.Context(), plain, true); err == nil || !strings.Contains(err.Error(), "access list") {
		t.Fatalf("writable ACL was not rejected: %v", err)
	}
}
