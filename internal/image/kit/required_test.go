package kit

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestRequiredRowsRealAssemblies(t *testing.T) {
	top, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		assembly string
		mustHave []string
	}{
		{
			assembly: "generic-26B131.json",
			mustHave: []string{"fl", "volgroup", "kdk", "efi_record", "oclp_source", "opencore_release", "virtualsmc_release", "ocbinarydata_hfsplus", "golden_gate_userspace", "hao_runtime", "darwin27_kernel", "tahoe_boot_donors", "tahoe_driverkit_donors"},
		},
		{
			assembly: "mbp92-26B131-beta-v0.0.1.json",
			mustHave: []string{"fl", "volgroup", "kdk", "efi_record", "oclp_source", "opencore_release", "oclp_hardware", "golden_gate_userspace", "darwin27_kernel", "tahoe_recovery_donors"},
		},
	} {
		t.Run(tc.assembly, func(t *testing.T) {
			rows, err := RequiredRows(context.Background(), top, filepath.Join(top, "release", "assemblies", tc.assembly))
			if err != nil {
				t.Fatalf("RequiredRows(%s): %v", tc.assembly, err)
			}
			for _, want := range tc.mustHave {
				if !slices.Contains(rows, want) {
					t.Errorf("RequiredRows(%s) missing %q (got %v)", tc.assembly, want, rows)
				}
			}
		})
	}
}
