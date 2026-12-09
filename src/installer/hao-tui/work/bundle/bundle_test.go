package bundle

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func makeSyntheticGPTImage(t *testing.T, path string, totalBytes int64) {
	t.Helper()
	sector := int64(512)
	totalSectors := uint64(totalBytes / sector)
	img := make([]byte, totalBytes)
	// Protective MBR
	img[446+4] = 0xEE
	binary.LittleEndian.PutUint32(img[446+12:446+16], uint32(totalSectors-1))
	img[510], img[511] = 0x55, 0xAA

	// One EFI partition spanning LBA 40 .. 1200 with non-zero and RLE data
	entries := make([]byte, 128*128)
	efiType := [16]byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}
	copy(entries[0:16], efiType[:])
	entries[16] = 0x11
	binary.LittleEndian.PutUint64(entries[32:40], 40)
	binary.LittleEndian.PutUint64(entries[40:48], 1200)
	entCRC := crc32.ChecksumIEEE(entries)

	hdr := make([]byte, 92)
	copy(hdr[0:8], "EFI PART")
	binary.LittleEndian.PutUint32(hdr[8:12], 0x00010000)
	binary.LittleEndian.PutUint32(hdr[12:16], 92)
	binary.LittleEndian.PutUint64(hdr[24:32], 1)
	binary.LittleEndian.PutUint64(hdr[32:40], totalSectors-1)
	binary.LittleEndian.PutUint64(hdr[40:48], 34)
	binary.LittleEndian.PutUint64(hdr[48:56], totalSectors-34)
	hdr[56] = 0x42
	binary.LittleEndian.PutUint64(hdr[72:80], 2)
	binary.LittleEndian.PutUint32(hdr[80:84], 128)
	binary.LittleEndian.PutUint32(hdr[84:88], 128)
	binary.LittleEndian.PutUint32(hdr[88:92], entCRC)
	binary.LittleEndian.PutUint32(hdr[16:20], crc32.ChecksumIEEE(hdr))

	copy(img[sector:sector+92], hdr)
	copy(img[2*sector:2*sector+int64(len(entries))], entries)
	// Fill some pattern data in chunk 1 (RLE) and chunk 2 (mixed)
	copy(img[40*sector:40*sector+100], bytes.Repeat([]byte("A"), 100))
	for i := int64(256 * 1024); i < 256*1024+4096; i++ {
		img[i] = byte(i * 31)
	}
	if err := os.WriteFile(path, img, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWriteCheckAndPythonInterop(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	makeSyntheticGPTImage(t, img, 2*1024*1024+1024) // includes a partial tail chunk

	out := filepath.Join(dir, "test-bundle")
	finish := []byte(`{"schema":1,"kind":"hao-finish"}` + "\n")
	if err := Write(t.Context(), nil, img, out, Options{
		Name:       "macOS 27 test",
		Model:      "MacBookPro9,2",
		MacOSBuild: "26B131",
		Finish:     finish,
	}); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), nil, out); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	kv, err := ReadImage(out)
	if err != nil {
		t.Fatal(err)
	}
	if kv["model"] != "MacBookPro9,2" || kv["sha256.FINISH.json"] == "" || kv["tail_index"] == "-1" {
		t.Fatalf("unexpected IMAGE: %+v", kv)
	}

	// Cross-check with Python ssdimg/streamfile.py check (same format ssdpush-agent reads)
	repoRoot, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	if py, err := exec.LookPath("python3.14"); err == nil {
		cmd := exec.Command(py, "-I", "-B", "-c",
			"import sys; sys.path.insert(0, sys.argv[1]); from ssdimg.streamfile import check; check(sys.argv[2])",
			filepath.Join(repoRoot, "src/installer"), out)
		if res, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Python ssdimg check rejected Go bundle: %v\n%s", err, res)
		}
	}

	// Tamper refusal: flip a byte in FINISH.json
	if err := os.WriteFile(filepath.Join(out, FinishFile), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), nil, out); err == nil || !strings.Contains(err.Error(), "FINISH.json: sha256 mismatch") {
		t.Fatalf("expected FINISH.json mismatch, got %v", err)
	}
	// Restore FINISH.json and flip a byte in stream.000
	if err := os.WriteFile(filepath.Join(out, FinishFile), finish, 0o644); err != nil {
		t.Fatal(err)
	}
	segPath := filepath.Join(out, "stream.000")
	seg, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatal(err)
	}
	seg[len(seg)-1] ^= 0xff
	if err := os.WriteFile(segPath, seg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), nil, out); err == nil {
		t.Fatal("expected stream corruption error, got nil")
	}
}
