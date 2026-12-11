package swift_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	regionFileMagic = "HAOREGF\x00"
	regionMagic     = "HAOSWRG\x00"
	graphMagic      = "HAOSWMD\x00"
	fnvOffset64     = 14695981039346656037
	fnvPrime64      = 1099511628211
)

func fnv1a64(b []byte, skipStart, skipEnd int) uint64 {
	var h uint64 = fnvOffset64
	for i, c := range b {
		if i >= skipStart && i < skipEnd {
			c = 0
		}
		h = (h ^ uint64(c)) * fnvPrime64
	}
	return h
}

func TestPriorRelease26B131WireFixture(t *testing.T) {
	fixturePath := filepath.Join("testdata", "prior_release_26B131.region")
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if len(data) < 32+64 {
		t.Fatalf("fixture too small: %d bytes", len(data))
	}

	// Verify HAOREGF v1 file header (32 bytes).
	if got := string(data[:8]); got != regionFileMagic {
		t.Fatalf("file magic = %q, want %q", got, regionFileMagic)
	}
	if ver := binary.LittleEndian.Uint32(data[8:12]); ver != 1 {
		t.Fatalf("file version = %d, want 1", ver)
	}
	if hdrSize := binary.LittleEndian.Uint32(data[12:16]); hdrSize != 32 {
		t.Fatalf("file header_size = %d, want 32", hdrSize)
	}

	// Verify HAOSWRG v1 region header (64 bytes, record_version 3, layout 1).
	reg := data[32:]
	if got := string(reg[:8]); got != regionMagic {
		t.Fatalf("region magic = %q, want %q", got, regionMagic)
	}
	regVer := binary.LittleEndian.Uint32(reg[8:12])
	recVer := binary.LittleEndian.Uint32(reg[12:16])
	regHdrSize := binary.LittleEndian.Uint32(reg[16:20])
	layout := binary.LittleEndian.Uint32(reg[20:24])
	images := binary.LittleEndian.Uint32(reg[24:28])
	entries := binary.LittleEndian.Uint32(reg[28:32])
	indexOff := binary.LittleEndian.Uint64(reg[40:48])
	regSize := binary.LittleEndian.Uint64(reg[48:56])
	regHash := binary.LittleEndian.Uint64(reg[56:64])

	if regVer != 1 || recVer != 3 || regHdrSize != 64 || layout != 1 {
		t.Fatalf("unexpected region header fields: ver=%d rec=%d hdr=%d layout=%d", regVer, recVer, regHdrSize, layout)
	}
	if images != 1 || entries != 1 || regSize != uint64(len(reg)) {
		t.Fatalf("unexpected counts/size: images=%d entries=%d size=%d (actual %d)", images, entries, regSize, len(reg))
	}
	hdrEnd := (indexOff + 72*uint64(entries) + 15) &^ 15
	if want := fnv1a64(reg[:hdrEnd], 56, 64); regHash != want {
		t.Fatalf("region hash = %#x, want %#x", regHash, want)
	}

	// Verify entry magic and FNV-1a 64 hash from the index row.
	entryOff := binary.LittleEndian.Uint64(reg[indexOff+48 : indexOff+56])
	entryLen := binary.LittleEndian.Uint64(reg[indexOff+56 : indexOff+64])
	entryHash := binary.LittleEndian.Uint64(reg[indexOff+64 : indexOff+72])
	entry := reg[entryOff : entryOff+entryLen]
	if !bytes.HasPrefix(entry, []byte(graphMagic)) {
		t.Fatalf("entry magic = %q, want %q", entry[:8], graphMagic)
	}
	if got := fnv1a64(entry, -1, -1); got != entryHash {
		t.Fatalf("entry hash = %#x, want %#x", got, entryHash)
	}
}

func TestSharedCABIWireCompatibility(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not available")
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "swmd_compat_harness")
	cmd := exec.Command(clang,
		"-std=gnu11", "-Wall", "-Wextra", "-Werror",
		"-I", filepath.Join(root, "cryptex/swift"),
		"-I", filepath.Join(root, "runtime/include"),
		filepath.Join(root, "producers/cryptex/swift/testdata/swmd_compat_harness.c"),
		filepath.Join(root, "cryptex/swift/hao/swmd_provider.c"),
		filepath.Join(root, "runtime/src/bridge/swift/swmd_region.c"),
		filepath.Join(root, "runtime/src/bridge/swift/swmd_graph.c"),
		filepath.Join(root, "runtime/src/bridge/swift/swmd.c"),
		"-o", bin,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile C wire-compat harness: %v\n%s", err, out)
	}
	fixture := filepath.Join(root, "producers/cryptex/swift/testdata/prior_release_26B131.region")
	out, err := exec.Command(bin, fixture).CombinedOutput()
	if err != nil {
		t.Fatalf("run C wire-compat harness: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "swmd-compat: ok") {
		t.Fatalf("unexpected harness output: %q", string(out))
	}
}
