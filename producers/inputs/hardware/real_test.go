package hardware

import (
	"encoding/json"
	"os"
	"testing"
)

// TestRealKDK prepares a real KDK: HAO_KDK_SOURCE (the kit's System/Library/Extensions) into the new folder HAO_KDK_OUT,
// and writes what it left out and cut to HAO_KDK_OUT.json.
func TestRealKDK(t *testing.T) {
	src, out := os.Getenv("HAO_KDK_SOURCE"), os.Getenv("HAO_KDK_OUT")
	if src == "" || out == "" {
		t.Skip("HAO_KDK_SOURCE or HAO_KDK_OUT is not set")
	}
	k, err := IntelKDK(t.Context(), nil, src, out)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out+".json", append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
