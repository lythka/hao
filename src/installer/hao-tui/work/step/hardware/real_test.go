package hardware

import (
	"encoding/json"
	"os"
	"testing"
)

// TestRealApply applies a real overlay to scratch roots: HAO_HW_ARTIFACT (the row oclp_hardware), HAO_HW_SYSTEM and
// HAO_HW_DATA (folders that stand for the volumes), HAO_HW_REPORT (the report to make). The files keep this account.
func TestRealApply(t *testing.T) {
	artifact := os.Getenv("HAO_HW_ARTIFACT")
	if artifact == "" {
		t.Skip("HAO_HW_ARTIFACT is not set")
	}
	system, err := os.OpenRoot(os.Getenv("HAO_HW_SYSTEM"))
	if err != nil {
		t.Fatal(err)
	}
	defer system.Close()
	data, err := os.OpenRoot(os.Getenv("HAO_HW_DATA"))
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	body, err := Apply(t.Context(), nil, Config{Artifact: artifact, System: system, Data: data,
		Report: os.Getenv("HAO_HW_REPORT"), UID: os.Getuid(), GID: os.Getgid()})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", body)
}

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
