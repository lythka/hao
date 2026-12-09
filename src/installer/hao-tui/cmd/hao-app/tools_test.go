package main

import (
	"encoding/binary"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/bundle"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/installer"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		tag, have string
		want      bool
	}{{"v0.0.2", "v0.0.1", true}, {"v0.0.1", "v0.0.1", false}, {"v0.0.1", "v0.0.1-beta.107", true}, {"v0.0.1", "v0.0.2-beta.1", false},
		{"v0.0.2-beta.1", "v0.0.1", false}, {"v0.10.0", "v0.9.9", true}, {"nonsense", "v0.0.1", false}, {"v0.0.2", "dev", false}} {
		if got := newer(c.tag, c.have); got != c.want {
			t.Errorf("%s after %s: %v", c.tag, c.have, got)
		}
	}
}

func TestNewest(t *testing.T) {
	to := "/lythka/hao-patcher/releases/tag/v0.0.2"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, to, http.StatusFound)
	}))
	defer s.Close()
	if tag, err := newest(t.Context(), s.URL); err != nil || tag != "v0.0.2" {
		t.Errorf("%q, %v", tag, err)
	}
	for _, to = range []string{"", "/lythka/hao-patcher/releases"} { // GitHub leads there when there is no release
		if tag, err := newest(t.Context(), s.URL); err == nil {
			t.Errorf("%q leads to %q", to, tag)
		}
	}
}

func makeSmallGPT(t *testing.T, p string) {
	t.Helper()
	const total = 1024 * 1024
	const sector = 512
	totalSectors := uint64(total / sector)
	img := make([]byte, total)
	img[446+4] = 0xEE
	binary.LittleEndian.PutUint32(img[446+12:446+16], uint32(totalSectors-1))
	img[510], img[511] = 0x55, 0xAA
	entries := make([]byte, 128*128)
	efiType := [16]byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}
	copy(entries[0:16], efiType[:])
	entries[16] = 0x11
	binary.LittleEndian.PutUint64(entries[32:40], 40)
	binary.LittleEndian.PutUint64(entries[40:48], 200)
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
	binary.LittleEndian.PutUint32(hdr[88:92], crc32.ChecksumIEEE(entries))
	binary.LittleEndian.PutUint32(hdr[16:20], crc32.ChecksumIEEE(hdr))
	copy(img[sector:sector+92], hdr)
	copy(img[2*sector:2*sector+int64(len(entries))], entries)
	if err := os.WriteFile(p, img, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImagesVerifyAndReportUseGoNotPython(t *testing.T) {
	home := t.TempDir()
	img := filepath.Join(t.TempDir(), "disk.img")
	makeSmallGPT(t, img)
	bundleDir := filepath.Join(home, "hao-images", "test-bundle")
	if err := os.MkdirAll(filepath.Dir(bundleDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := bundle.Write(t.Context(), nil, img, bundleDir, bundle.Options{Name: "test-bundle", Model: "MacBookPro9,2"}); err != nil {
		t.Fatal(err)
	}

	m := &maker{hao: installer.Hao{Python: "/nonexistent/python-must-not-run", Host: &engine.Fake{}}}
	tl := &tools{maker: m, home: home, index: filepath.Join(t.TempDir(), "images.json")}

	// Verify bundle in Go with no Python
	vtask := tl.Verify(engine.Image{ImageRec: engine.ImageRec{Path: bundleDir, Name: "test-bundle"}})
	vjob := work.Begin(t.Context(), vtask.Plan, vtask.Work)
	for range vjob.Events() {
	}
	if err := vjob.Wait(); err != nil {
		t.Fatalf("Go tools.Verify failed: %v", err)
	}

	// Report in Go with no Python
	rtask := release{tl}.Report()
	rjob := work.Begin(t.Context(), rtask.Plan, rtask.Work)
	for range rjob.Events() {
	}
	if err := rjob.Wait(); err != nil {
		t.Fatalf("Go release.Report failed: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(home, "hao-report-*.txt"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 report file in %s, got %v", home, matches)
	}
	content, err := os.ReadFile(matches[0])
	if err != nil || !strings.Contains(string(content), "hao report") {
		t.Fatalf("unexpected report file: err=%v len=%d", err, len(content))
	}

	// Subcommands registered cleanly
	rootCmd := command()
	got := map[string]bool{}
	for _, c := range rootCmd.Commands() {
		got[c.Name()] = true
	}
	for _, want := range []string{"make", "doctor", "licenses", "install", "report", "build-image"} {
		if !got[want] {
			t.Errorf("missing subcommand %q", want)
		}
	}
}
