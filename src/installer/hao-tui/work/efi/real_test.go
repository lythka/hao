package efi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// TestTheRealTrees makes trees from a real record and the real archives:
//
//	HAO_EFI_RECORD      the record (pipeline/efi-record make)
//	HAO_EFI_OCLP_SOURCE, HAO_EFI_OPENCORE, HAO_EFI_VIRTUALSMC, HAO_EFI_HFSPLUS   the archives it names
//	HAO_EFI_OUT         a new folder: each tree stays at OUT/KEY, for pipeline/efi-record compare with build-efi.py's
//	HAO_EFI_KEYS        the trees, as "oclp/MacBookPro9,2,qemu_reference/generic"; without it, every tree of the record
//
// Make itself refuses a tree that is not entry for entry the record's; the comparison with the Python-made trees is the
// compare command's.
func TestTheRealTrees(t *testing.T) {
	file, out := os.Getenv("HAO_EFI_RECORD"), os.Getenv("HAO_EFI_OUT")
	if file == "" || out == "" {
		t.Skip("HAO_EFI_RECORD and HAO_EFI_OUT are not set")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	archives := map[string]Archive{}
	for name, env := range map[string]string{OCLPSource: "HAO_EFI_OCLP_SOURCE", OpenCore: "HAO_EFI_OPENCORE", VirtualSMC: "HAO_EFI_VIRTUALSMC", HFSPlus: "HAO_EFI_HFSPLUS"} {
		if p := os.Getenv(env); p != "" {
			archives[name] = Archive{Path: p, Pin: apple27.Pin{SHA256: r.Archives[name].SHA256}}
		}
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range r.Trees {
			if !yield(k) {
				return
			}
		}
	})
	if s := os.Getenv("HAO_EFI_KEYS"); s != "" {
		keys = strings.Split(s, ",")
	}
	workDir := filepath.Join(out, ".work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		base, name, _ := strings.Cut(key, "/")
		c := Config{Record: file, RecordPin: apple27.Pin{SHA256: work.SHA256(raw)}, Base: base, Name: name, Settings: r.Trees[key].Settings,
			Archives: archives, Work: workDir, Out: filepath.Join(out, key)}
		if err := os.MkdirAll(filepath.Dir(c.Out), 0o755); err != nil {
			t.Fatal(err)
		}
		end, err := run(t, c, nil)
		if err != nil || !end.State.OK() {
			var s *work.Stop
			if errors.As(err, &s) {
				err = fmt.Errorf("%w (%v)", err, s.Err)
			}
			t.Errorf("%s: %v %v", key, end.State, err)
			continue
		}
		t.Logf("%s: %s", key, end.Note)
	}
	if left, err := os.ReadDir(workDir); err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
}
