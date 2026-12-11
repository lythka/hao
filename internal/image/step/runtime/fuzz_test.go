package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzStamp: a damaged kernel collection or kext is refused with an error, never a fault.
func FuzzStamp(f *testing.F) {
	const vm = 0xffffff8000200000
	syms := map[string]uint64{"_printf": vm + 0x100, "_image_activation_callbacks": vm, "_IOSleep": vm + 0x200,
		"_ml_set_interrupts_enabled": vm + 0x300, "_sysctl_register_oid": vm + 0x400}
	f.Add(kernelCollection("com.apple.kernel", [4]uint64{vm + 0x10, vm + 0x20, vm + 0x30, 0}, syms, true))
	f.Add(kextBinary(stampSize, stampMagic, stampVersion))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		id, err := KernelIdentity(data)
		if err != nil {
			id = &Identity{}
		}
		id.Stamped(data)
		match(data, 0, 0, template())
	})
}

// FuzzStubBinding: the scan of a System reads any file.
func FuzzStubBinding(f *testing.F) {
	for _, kind := range []string{"fat", "macho"} {
		entries, _ := os.ReadDir(filepath.Join("../../../../internal/engine/codesig/testdata/corpus", kind))
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join("../../../../internal/engine/codesig/testdata/corpus", kind, e.Name()))
			f.Add(b)
		}
	}
	f.Add(haoStub("6", true))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		stubBinding(data, nil)
		haoSlice(data)
	})
}
