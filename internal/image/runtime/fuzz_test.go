package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/internal/engine/codesig"
)

// FuzzMachO: every reader of a program or a stub ends with a result or an error on any bytes.
func FuzzMachO(f *testing.F) {
	for _, kind := range []string{"fat", "macho"} {
		entries, _ := os.ReadDir(filepath.Join("../../../internal/engine/codesig/testdata/corpus", kind))
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join("../../../internal/engine/codesig/testdata/corpus", kind, e.Name()))
			f.Add(b)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		eligible(data)
		analyse(data)
		for _, mo := range [][]byte{codesig.ArmSlice(data), data} {
			if mo == nil {
				continue
			}
			carriedSections(mo)
			usesObjC(mo)
			dylibCommands(mo)
			rpathsOf(mo, "x")
			buildVersion(mo, "x")
			firstSectionOffset(mo)
			pagezeroCheck(mo)
			cxxOrdinals("x", mo)
			if len(mo) >= 32 {
				checkRules(mo)
				cdFlags(mo)
				applyIdentity(mo, mo, nil)
			}
		}
	})
}

func FuzzDropped(f *testing.F) {
	f.Add([]byte("usr/bin/x self aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb # c\n"))
	f.Fuzz(func(t *testing.T, data []byte) { readDropped("f", data) })
}
