package installer

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/disk/bundle"
	"github.com/lythka/hao/internal/image/assemble"
	"github.com/lythka/hao/internal/disk/usb"
	"github.com/lythka/hao/internal/plan/jobs"
	"github.com/lythka/hao/internal/plan/sys"
)

type fakeAssemblerRoot struct {
	gotReq jobs.AssembleRequest
	onMake func(req jobs.AssembleRequest) error
}

func (f *fakeAssemblerRoot) Erase(context.Context, jobs.Target, int) (jobs.Volumes, error) {
	return jobs.Volumes{}, nil
}
func (f *fakeAssemblerRoot) Recovery(context.Context, jobs.RecoveryRequest, *work.Report) error {
	return nil
}
func (f *fakeAssemblerRoot) Eject(context.Context, jobs.Target) error { return nil }
func (f *fakeAssemblerRoot) Close() error                             { return nil }
func (f *fakeAssemblerRoot) Assemble(_ context.Context, req jobs.AssembleRequest, _ *work.Report) error {
	f.gotReq = req
	if f.onMake != nil {
		return f.onMake(req)
	}
	return nil
}

func writeFakeGPT(t *testing.T, p string, totalBytes int64) {
	t.Helper()
	sector := int64(512)
	totalSectors := uint64(totalBytes / sector)
	img := make([]byte, totalBytes)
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

func TestBuildImageGoNoPython(t *testing.T) {
	top := t.TempDir()
	// Mirror minimal store/tmp inside top so prepareImage works cleanly
	if err := os.MkdirAll(filepath.Join(top, "store", "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	kitDir := t.TempDir()
	vg := filepath.Join(t.TempDir(), "volgroup")
	if err := os.WriteFile(vg, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	fake := &fakeAssemblerRoot{onMake: func(req jobs.AssembleRequest) error {
		if err := os.MkdirAll(filepath.Join(req.LocalDir, "work"), 0o755); err != nil {
			return err
		}
		writeFakeGPT(t, filepath.Join(req.LocalDir, "target.img"), 1024*1024)
		buildJSON := `{"finish":{"kinds":["firmlinks","snapshot"],"system_volume":"11111111-2222-3333-4444-555555555555","firmlinks":[["/Users","Users"]]}}`
		return os.WriteFile(filepath.Join(req.LocalDir, "work", "build.json"), []byte(buildJSON), 0o644)
	}}

	o := &Order{
		Hao: Hao{
			Top:    top,
			Python: "/nonexistent/python-must-not-be-used",
			Host:   &engine.Fake{},
		},
		Release: &engine.Release{Version: "v0.0.1-test", GoldenBuild: "26B131", OCLP: "2.4.1"},
		Data:    engine.Data{MacOS: map[string]string{"26B131": "27.2.1"}},
		record:  write.Record{Model: "MacBookPro9,2", Target: "mbp92", GoldenBuild: "26B131"},
		// the root helper takes no files since 1B: no Python or livepatch.py can be passed to it
		admin: func(_ diskio.Session, _ string) (jobs.Privileged, error) { return fake, nil },
	}

	outDir := filepath.Join(t.TempDir(), "macOS-27-26B131-MacBookPro9-2")
	plan := o.ImagePlan("macOS-27-26B131-MacBookPro9-2", true)
	job := jobs.Begin(t.Context(), plan, o.BuildImage(ImageOptions{
		Name:     "macOS-27-26B131-MacBookPro9-2",
		OutDir:   outDir,
		KitDir:   kitDir,
		VolGroup: vg,
	}))
	for range job.Events() {
	}
	if err := job.Wait(); err != nil {
		t.Fatalf("BuildImage failed: %v", err)
	}
	if len(fake.gotReq.Finish) != 2 || fake.gotReq.Finish[0] != "firmlinks" || fake.gotReq.Finish[1] != "snapshot" {
		t.Fatalf("expected deferred finish on everyday build Mac, got %v", fake.gotReq.Finish)
	}
	if err := bundle.Check(t.Context(), nil, outDir); err != nil {
		t.Fatalf("bundle.Check failed: %v", err)
	}
	finBytes, err := os.ReadFile(filepath.Join(outDir, "FINISH.json"))
	if err != nil {
		t.Fatalf("FINISH.json missing: %v", err)
	}
	fin, err := assemble.ParseFinish(finBytes)
	if err != nil || fin.System == nil || !fin.System.Snapshot || len(fin.System.Firmlinks) != 1 {
		t.Fatalf("unexpected parsed FINISH.json: %v %+v", err, fin)
	}
}

func TestBuildImagePreflightStopsOnLowDiskSpace(t *testing.T) {
	was := imageFreeBytes
	imageFreeBytes = func(string) (uint64, error) { return 5 << 30, nil }
	t.Cleanup(func() { imageFreeBytes = was })

	top := t.TempDir()
	o := &Order{
		Hao:     Hao{Top: top, Host: &engine.Fake{}},
		Release: &engine.Release{Version: "v0.0.1-test", GoldenBuild: "26B131", OCLP: "2.4.1"},
		Data:    engine.Data{MacOS: map[string]string{"26B131": "27.2.1"}},
		record:  write.Record{Model: "MacBookPro9,2", Target: "mbp92", GoldenBuild: "26B131"},
	}
	outDir := filepath.Join(t.TempDir(), "low-space-test")
	plan := o.ImagePlan("low-space-test", true)
	job := jobs.Begin(t.Context(), plan, o.BuildImage(ImageOptions{Name: "low-space-test", OutDir: outDir, KitDir: t.TempDir()}))
	for range job.Events() {
	}
	err := job.Wait()
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.What, "not enough free disk space") {
		t.Fatalf("expected low disk space Stop, got %v", err)
	}
}

func TestBuildImageResolvesSymlinkedStoreTmp(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realStore := filepath.Join(base, "real-store")
	if err := os.MkdirAll(filepath.Join(realStore, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(base, "checkout")
	if err := os.MkdirAll(top, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realStore, filepath.Join(top, "store")); err != nil {
		t.Fatal(err)
	}
	kitDir := filepath.Join(base, "kit")
	if err := os.MkdirAll(kitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	vg := filepath.Join(base, "volgroup")
	if err := os.WriteFile(vg, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := &fakeAssemblerRoot{onMake: func(req jobs.AssembleRequest) error {
		if err := os.MkdirAll(filepath.Join(req.LocalDir, "work"), 0o755); err != nil {
			return err
		}
		writeFakeGPT(t, filepath.Join(req.LocalDir, "target.img"), 1024*1024)
		return nil
	}}
	o := &Order{
		Hao:     Hao{Top: top, Host: &engine.Fake{}},
		Release: &engine.Release{Version: "v0.0.1-test", GoldenBuild: "26B131", OCLP: "2.4.1"},
		Data:    engine.Data{MacOS: map[string]string{"26B131": "27.2.1"}},
		record:  write.Record{Model: "MacBookPro9,2", Target: "mbp92", GoldenBuild: "26B131"},
		admin:   func(_ diskio.Session, _ string) (jobs.Privileged, error) { return fake, nil },
	}
	outDir := filepath.Join(base, "out", "symlink-store-test")
	plan := o.ImagePlan("symlink-store-test", true)
	job := jobs.Begin(t.Context(), plan, o.BuildImage(ImageOptions{Name: "symlink-store-test", OutDir: outDir, KitDir: kitDir, VolGroup: vg}))
	for range job.Events() {
	}
	if err := job.Wait(); err != nil {
		t.Fatalf("BuildImage failed: %v", err)
	}
	wantPrefix := filepath.Join(realStore, "tmp", "image-")
	if !strings.HasPrefix(fake.gotReq.LocalDir, wantPrefix) {
		t.Fatalf("expected canonical LocalDir under %s, got %s", wantPrefix, fake.gotReq.LocalDir)
	}
}

func TestBuildImagePreflightChecksAPFSToolsAndLogsOK(t *testing.T) {
	wasTools := imageCheckCryptexTools
	imageCheckCryptexTools = func() error { return errors.New("missing apfs_prepare_cryptex") }
	t.Cleanup(func() { imageCheckCryptexTools = wasTools })

	top := t.TempDir()
	o := &Order{
		Hao:     Hao{Top: top, Host: engine.System{}},
		Release: &engine.Release{Version: "v0.0.1-test", GoldenBuild: "26B131", OCLP: "2.4.1"},
		Data:    engine.Data{MacOS: map[string]string{"26B131": "27.2.1"}},
		record:  write.Record{Model: "MacBookPro9,2", Target: "mbp92", GoldenBuild: "26B131"},
	}
	outDir := filepath.Join(t.TempDir(), "missing-tools-test")
	plan := o.ImagePlan("missing-tools-test", true)
	job := jobs.Begin(t.Context(), plan, o.BuildImage(ImageOptions{Name: "missing-tools-test", OutDir: outDir, KitDir: t.TempDir()}))
	for range job.Events() {
	}
	err := job.Wait()
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.What, "APFS cryptex tools") {
		t.Fatalf("expected APFS cryptex tools Stop, got %v", err)
	}

	// Passing preflight emits a visible log line before slow work.
	imageCheckCryptexTools = func() error { return nil }
	o.Host = &engine.Fake{}
	fake := &fakeAssemblerRoot{onMake: func(jobs.AssembleRequest) error { return errors.New("stop after preflight") }}
	o.admin = func(_ diskio.Session, _ string) (jobs.Privileged, error) { return fake, nil }
	vg := filepath.Join(t.TempDir(), "volgroup")
	if err := os.WriteFile(vg, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	job2 := jobs.Begin(t.Context(), plan, o.BuildImage(ImageOptions{Name: "log-preflight-test", OutDir: filepath.Join(t.TempDir(), "log-preflight-test"), KitDir: t.TempDir(), VolGroup: vg}))
	var lines []string
	for batch := range job2.Events() {
		for _, ev := range batch {
			if l, ok := ev.(work.Line); ok {
				lines = append(lines, l.Text)
			}
		}
	}
	_ = job2.Wait()
	found := false
	for _, l := range lines {
		if strings.HasPrefix(l, "preflight: ok (") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected preflight ok log line, got %v", lines)
	}
}

func TestPreflightRowClosureFailsFast(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// Use a clean top directory with no local store/ so only release.json rows satisfy closure.
	top := t.TempDir()
	for _, dir := range []string{"patches", "release"} {
		if err := os.Symlink(filepath.Join(repo, dir), filepath.Join(top, dir)); err != nil {
			t.Fatal(err)
		}
	}
	ij := &imageJob{
		job: &job{
			Order: &Order{
				Hao:      Hao{Top: top},
				Release:  &engine.Release{Version: "v0.0.1-test", Assembly: "generic-26B131"},
				assembly: filepath.Join(top, "release", "assemblies", "generic-26B131.json"),
			},
		},
	}
	err = ij.checkRowClosure()
	if err == nil {
		t.Fatal("expected checkRowClosure to fail on empty release")
	}
	var stop *work.Stop
	if !errors.As(err, &stop) {
		t.Fatalf("expected *work.Stop, got %T: %v", err, err)
	}
	for _, want := range []string{"volgroup", "efi_record", "hao_app"} {
		if !strings.Contains(stop.Why, want) {
			t.Errorf("expected missing row %q in stop.Why, got: %s", want, stop.Why)
		}
	}
}
