package kit_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"howett.net/plist"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/work"
	write "github.com/lythka/hao/internal/disk/usb"
	"github.com/lythka/hao/internal/image/kit"
)

type usbFakeHost struct {
	info map[string]map[string]string
}

func (h *usbFakeHost) Run(_ context.Context, argv ...string) ([]byte, error) {
	return plist.Marshal(h.info[argv[len(argv)-1]], plist.XMLFormat)
}

func TestInstalledListChecksTheWrittenKit(t *testing.T) {
	dir := t.TempDir()
	host := &usbFakeHost{info: map[string]map[string]string{}}
	mkVol := func(name, dev string) diskio.Volume {
		m := filepath.Join(dir, "vols", name)
		if err := os.MkdirAll(m, 0o755); err != nil {
			t.Fatal(err)
		}
		v := diskio.Volume{Device: dev, Mount: m, UUID: "UUID-" + dev}
		host.info[m] = map[string]string{"DeviceIdentifier": dev, "ParentWholeDisk": "disk4", "VolumeUUID": v.UUID}
		return v
	}
	vols := diskio.Volumes{
		EFI:  mkVol("EFI", "disk4s1"),
		Boot: mkVol("HAOBOOT", "disk4s2"),
		Kit:  mkVol("HAO", "disk4s3"),
	}
	d, err := write.Open(t.Context(), host, "disk4", vols)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	stagedKit := filepath.Join(dir, "kit")
	haoDir := filepath.Join(dir, "hao")
	if err := os.MkdirAll(filepath.Join(haoDir, "tools", "hao"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(haoDir, "tools", "hao", "README.md"), []byte("hao"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeF := func(p, data string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	writeF(filepath.Join(stagedKit, "kit.json"), `{"schema":1}`, 0o644)
	writeF(filepath.Join(stagedKit, "patches.txt"), "recipe\n", 0o644)
	writeF(filepath.Join(stagedKit, "py-x86_64/bin/python3.12"), "#!/bin/sh\n", 0o775)
	writeF(filepath.Join(stagedKit, "cryptex-cache/in"), "unused", 0o644)

	data := strings.Repeat("matching contents", 128)
	writeF(filepath.Join(stagedKit, "bin/part"), data, 0o644)
	writeF(filepath.Join(stagedKit, "lib/part"), data, 0o755)
	if err := os.Symlink("missing", filepath.Join(stagedKit, "dangling")); err != nil {
		t.Fatal(err)
	}

	inPlace := filepath.Join(dir, "in-place")
	writeF(filepath.Join(inPlace, "filesystem.dmg"), "sys-img", 0o644)
	if err := kit.RecordInstalled(t.Context(), nil, stagedKit, inPlace); err != nil {
		t.Fatal(err)
	}
	k := write.Kit{
		Staged: stagedKit,
		Hao:    haoDir,
		Record: write.Record{Model: "MacBookPro9,2", Target: "mbp92", Assembly: "mbp92-26B131"},
	}
	if _, err := work.RunStep(t.Context(), "write-kit", func(ctx context.Context, rep *work.Report) error {
		return d.WriteKit(ctx, rep, k)
	}); err != nil {
		t.Fatal(err)
	}
	result := filepath.Join(vols.Kit.Mount, "kit")
	if err := kit.CheckKit(result, true)(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(result, "cryptex-cache/in")); err == nil {
		t.Fatal("wrote unused sealed images")
	}
	var st1, st2 unix.Stat_t
	if err := unix.Lstat(filepath.Join(result, "bin/part"), &st1); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lstat(filepath.Join(result, "lib/part"), &st2); err != nil {
		t.Fatal(err)
	}
	if st1.Ino == st2.Ino {
		t.Fatal("same contents with different modes became hard links")
	}
	if info, err := os.Stat(filepath.Join(result, "py-x86_64/bin/python3.12")); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("python3.12 mode = %v, err = %v", info, err)
	}
}
