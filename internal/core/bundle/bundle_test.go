package bundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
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
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if py, err := exec.LookPath("python3.14"); err == nil {
		cmd := exec.Command(py, "-I", "-B", "-c",
			"import sys; sys.path.insert(0, sys.argv[1]); from ssdimg.streamfile import check; check(sys.argv[2])",
			filepath.Join(repoRoot, "internal/install/ssd"), out)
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

// python314 runs Python 3.14's ssdimg (zstd built in) on ARGS, or skips the test.
func python314(t *testing.T, code string, args ...string) {
	t.Helper()
	py, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("python3.14 is not installed")
	}
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"-I", "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1]); " + code, filepath.Join(repoRoot, "internal/install/ssd")}, args...)
	if res, err := exec.Command(py, argv...).CombinedOutput(); err != nil {
		t.Fatalf("python3.14 %s: %v\n%s", code, err, res)
	}
}

func TestChunksAreCompressed(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	makeSyntheticGPTImage(t, img, 2*1024*1024)
	out := filepath.Join(dir, "b")
	if err := Write(t.Context(), nil, img, out, Options{}); err != nil {
		t.Fatal(err)
	}
	kv, err := ReadImage(out)
	if err != nil {
		t.Fatal(err)
	}
	if kv["compression"] != "zstd" || kv["data_frames"] == "0" {
		t.Fatalf("IMAGE: %+v", kv)
	}
	// every data chunk of the synthetic image is mostly zeros: compressed it is far smaller than a chunk
	frames, _ := strconv.Atoi(kv["data_frames"])
	stream, _ := strconv.Atoi(kv["stream_bytes"])
	if stream > frames*DefaultChunk/8 {
		t.Fatalf("%d data frames in %d stream bytes: not compressed", frames, stream)
	}
}

func TestPythonBundlePassesCheck(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	makeSyntheticGPTImage(t, img, 2*1024*1024+1024)
	out := filepath.Join(dir, "py")
	python314(t, "from ssdimg.streamfile import export_image; export_image(sys.argv[2], sys.argv[3], 'py')", img, out)
	if kv, err := ReadImage(out); err != nil || kv["compression"] != "zstd" {
		t.Fatalf("Python bundle IMAGE: %+v %v", kv, err)
	}
	if err := Check(t.Context(), nil, out); err != nil {
		t.Fatalf("Go Check refused Python's bundle: %v", err)
	}
	// Python and Go keep the same chunks with the same hashes: the index differs only in sizes and stream offsets
	gout := filepath.Join(dir, "go")
	if err := Write(t.Context(), nil, img, gout, Options{}); err != nil {
		t.Fatal(err)
	}
	pi, _ := os.ReadFile(filepath.Join(out, "index.bin"))
	gi, _ := os.ReadFile(filepath.Join(gout, "index.bin"))
	if len(pi) != len(gi) {
		t.Fatalf("index sizes %d (Python) and %d (Go)", len(pi), len(gi))
	}
	for k := 0; k < len(pi); k += entrySize {
		p, g := pi[k:k+entrySize], gi[k:k+entrySize]
		if p[0] != g[0] || !bytes.Equal(p[16:28], g[16:28]) || !bytes.Equal(p[32:52], g[32:52]) {
			t.Fatalf("index entry %d differs: Python %x, Go %x", k/entrySize, p, g)
		}
	}
}

// rawFrame is a zstd frame of raw blocks, as Python writes without zstd (compression=none bundles).
func rawFrame(data []byte) []byte {
	out := binary.LittleEndian.AppendUint32([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}, uint32(len(data)))
	for off := 0; off < len(data); off += 128 << 10 {
		end := min(off+128<<10, len(data))
		hdr := uint32(end-off) << 3
		if end == len(data) {
			hdr |= 1
		}
		out = append(append(out, byte(hdr), byte(hdr>>8), byte(hdr>>16)), data[off:end]...)
	}
	return out
}

// rewriteFrames puts FRAME(raw chunk) in place of every data frame of bundle DIR and fixes index.bin and IMAGE to match.
func rewriteFrames(t *testing.T, dir string, frame func([]byte) []byte) {
	t.Helper()
	kv, err := ReadImage(dir)
	if err != nil {
		t.Fatal(err)
	}
	idx, _ := os.ReadFile(filepath.Join(dir, "index.bin"))
	seg, _ := os.ReadFile(filepath.Join(dir, "stream.000"))
	dec, _ := zstd.NewReader(nil)
	defer dec.Close()
	var out []byte
	for k := 0; k < len(idx); k += entrySize {
		e := idx[k : k+entrySize]
		pos, clen := binary.LittleEndian.Uint64(e[8:16]), binary.LittleEndian.Uint32(e[28:32])
		binary.LittleEndian.PutUint64(e[8:16], uint64(len(out)))
		if e[0] != 'D' {
			out = append(out, seg[pos:pos+13]...)
			continue
		}
		raw, err := dec.DecodeAll(seg[pos+37:pos+37+uint64(clen)], nil)
		if err != nil {
			t.Fatal(err)
		}
		blob := frame(raw)
		binary.LittleEndian.PutUint32(e[28:32], uint32(len(blob)))
		hdr := append([]byte{}, seg[pos:pos+37]...)
		binary.LittleEndian.PutUint32(hdr[33:37], uint32(len(blob)))
		out = append(append(out, hdr...), blob...)
	}
	_ = os.WriteFile(filepath.Join(dir, "index.bin"), idx, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "stream.000"), out, 0o644)
	sum := sha256.Sum256(idx)
	text, _ := os.ReadFile(filepath.Join(dir, "IMAGE"))
	text = bytes.Replace(text, []byte(kv["sha256.index.bin"]), []byte(hex.EncodeToString(sum[:])), 1)
	_ = os.WriteFile(filepath.Join(dir, "IMAGE"), text, 0o644)
}

func TestRawFrameBundlePassesCheck(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	makeSyntheticGPTImage(t, img, 2*1024*1024)
	out := filepath.Join(dir, "b")
	if err := Write(t.Context(), nil, img, out, Options{}); err != nil {
		t.Fatal(err)
	}
	rewriteFrames(t, out, rawFrame)
	if err := Check(t.Context(), nil, out); err != nil {
		t.Fatalf("a bundle of raw frames: %v", err)
	}
	python314(t, "from ssdimg.streamfile import check; check(sys.argv[2])", out)
}

func TestFrameWithoutContentSizeRefused(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	makeSyntheticGPTImage(t, img, 2*1024*1024)
	out := filepath.Join(dir, "b")
	if err := Write(t.Context(), nil, img, out, Options{}); err != nil {
		t.Fatal(err)
	}
	// a streamed frame has no content size: ssdpush-agent cannot size its buffer, so Check refuses it too
	rewriteFrames(t, out, func(raw []byte) []byte {
		var b bytes.Buffer
		w, _ := zstd.NewWriter(&b)
		_, _ = w.Write(raw)
		_ = w.Close()
		return b.Bytes()
	})
	if err := Check(t.Context(), nil, out); err == nil || !strings.Contains(err.Error(), "with its size") {
		t.Fatalf("want a refusal of a frame without its size, got %v", err)
	}
}

func TestVerifyOnWriteMultiSegmentAndCheckMetadata(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	makeSyntheticGPTImage(t, img, 2*1024*1024+1024)
	out := filepath.Join(dir, "multi")
	finish := []byte(`{"schema":1,"kind":"hao-finish"}` + "\n")
	if err := Write(t.Context(), nil, img, out, Options{
		Name:          "multi-seg",
		Finish:        finish,
		SegmentSize:   128, // force multiple segments so rotation + final segment both verify in-flight
		VerifyOnWrite: true,
	}); err != nil {
		t.Fatalf("Write with VerifyOnWrite failed: %v", err)
	}
	kv, err := ReadImage(out)
	if err != nil {
		t.Fatal(err)
	}
	segs, _ := strconv.Atoi(kv["segments"])
	if segs < 2 {
		t.Fatalf("expected >= 2 segments for multi-segment test, got %d", segs)
	}
	if err := CheckMetadata(t.Context(), nil, out); err != nil {
		t.Fatalf("CheckMetadata failed: %v", err)
	}
	if err := Check(t.Context(), nil, out); err != nil {
		t.Fatalf("full Check failed: %v", err)
	}
	// Missing segment must be caught by CheckMetadata too.
	if err := os.Remove(filepath.Join(out, "stream.000")); err != nil {
		t.Fatal(err)
	}
	if err := CheckMetadata(t.Context(), nil, out); err == nil || !strings.Contains(err.Error(), "stream.000") {
		t.Fatalf("expected missing stream.000 error, got %v", err)
	}
}
