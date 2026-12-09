package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/bundle"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
)

func repoTop(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "tools", "hao", "data", "security-statement.txt")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repo root from %s", wd)
		}
		dir = parent
	}
}

type fakeHost struct {
	mu      sync.Mutex
	calls   [][]string
	handler func(argv []string) ([]byte, error)
}

func (f *fakeHost) Run(_ context.Context, argv ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{}, argv...))
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(argv)
	}
	return nil, errors.New("unexpected host call: " + strings.Join(argv, " "))
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   []assemble.Call
	handler func(c assemble.Call) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, c assemble.Call) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(c)
	}
	return nil, nil
}

func plistDict(entries string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>` + entries + `</dict></plist>`)
}

func diskHost(t *testing.T, opts struct {
	internal   bool
	virtual    bool
	size       int64
	rootDev    string
	dfDev      string
	devicePath string
	csr        string
	bootArgs   string
}) *fakeHost {
	t.Helper()
	if opts.size == 0 {
		opts.size = 250_000_000_000
	}
	if opts.rootDev == "" {
		opts.rootDev = "disk2s1"
	}
	if opts.dfDev == "" {
		opts.dfDev = "/dev/disk3s2"
	}
	if opts.devicePath == "" {
		opts.devicePath = "IODeviceTree:/PCI0@0/SATA@1F,2/PRT0@0/PMP@0/@0:0"
	}
	if opts.csr == "" {
		opts.csr = "csr-active-config\t%03%08%00%00"
	}
	if opts.bootArgs == "" {
		opts.bootArgs = "boot-args\tamfi=0x80"
	}
	internalTag := "<false/>"
	if opts.internal {
		internalTag = "<true/>"
	}
	vp := "Physical"
	if opts.virtual {
		vp = "Virtual"
	}
	return &fakeHost{handler: func(argv []string) ([]byte, error) {
		key := strings.Join(argv, " ")
		switch {
		case key == "diskutil info -plist disk0":
			return plistDict(fmt.Sprintf(`
				<key>WholeDisk</key><true/>
				<key>Internal</key>%s
				<key>Removable</key><false/>
				<key>RemovableMedia</key><false/>
				<key>Ejectable</key><false/>
				<key>VirtualOrPhysical</key><string>%s</string>
				<key>BusProtocol</key><string>SATA</string>
				<key>MediaName</key><string>APPLE SSD SM256E</string>
				<key>DeviceTreePath</key><string>%s</string>
				<key>TotalSize</key><integer>%d</integer>
			`, internalTag, vp, opts.devicePath, opts.size)), nil
		case key == "diskutil info -plist /":
			return plistDict(fmt.Sprintf(`<key>DeviceIdentifier</key><string>%s</string>`, opts.rootDev)), nil
		case key == "diskutil apfs list -plist":
			return plistDict(`<key>Containers</key><array></array>`), nil
		case key == "diskutil list -plist disk0":
			return plistDict(`<key>AllDisksAndPartitions</key><array><dict>
				<key>Partitions</key><array><dict><key>DiskUUID</key><string>11111111-1111-1111-1111-111111111111</string></dict></array>
			</dict></array>`), nil
		case key == "diskutil list -plist internal physical":
			return plistDict(`<key>WholeDisks</key><array><string>disk0</string></array>`), nil
		case key == "diskutil list -plist external physical":
			return plistDict(`<key>WholeDisks</key><array></array>`), nil
		case len(argv) >= 2 && argv[0] == "df" && argv[1] == "-P":
			return []byte("Filesystem 512-blocks Used Available Capacity Mounted on\n" + opts.dfDev + " 100 10 90 10% /Volumes/HAO\n"), nil
		case key == "nvram csr-active-config":
			return []byte(opts.csr + "\n"), nil
		case key == "nvram boot-args":
			return []byte(opts.bootArgs + "\n"), nil
		case len(argv) >= 2 && argv[0] == "diskutil" && argv[1] == "enableOwnership":
			return []byte("File system user/group ownership enabled\n"), nil
		default:
			return nil, errors.New("unhandled host command: " + key)
		}
	}}
}

func makeStickDir(t *testing.T) (stickDir, kitDir string) {
	t.Helper()
	stickDir = t.TempDir()
	kitDir = filepath.Join(stickDir, "kit")
	if err := os.MkdirAll(kitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	kitJSON := []byte(`{"schema":1,"config":{}}` + "\n")
	if err := os.WriteFile(filepath.Join(kitDir, "kit.json"), kitJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	stickJSON := []byte(`{"schema":1,"release_sha256":null,"hao_commit":"deadbeef12345678"}` + "\n")
	if err := os.WriteFile(filepath.Join(stickDir, "stick.json"), stickJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	hashOf := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	manifest := map[string]any{
		"format":         1,
		"bytes":          len(kitJSON) + len(stickJSON),
		"release_sha256": nil,
		"links":          map[string]any{},
		"files": map[string]any{
			"kit/kit.json": map[string]any{"mode": "0644", "size": len(kitJSON), "sha256": hashOf(kitJSON)},
			"stick.json":   map[string]any{"mode": "0644", "size": len(stickJSON), "sha256": hashOf(stickJSON)},
		},
	}
	mb, _ := json.MarshalIndent(manifest, "", " ")
	if err := os.WriteFile(filepath.Join(stickDir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	return stickDir, kitDir
}

func TestEarlyConfirmExit2(t *testing.T) {
	err := Run(t.Context(), Options{Top: repoTop(t), Confirm: "YES"})
	if CodeOf(err) != ExitUsage {
		t.Fatalf("want exit %d, got %d (%v)", ExitUsage, CodeOf(err), err)
	}
}

func TestStickTamperRefusedBeforeDiskExit4(t *testing.T) {
	stickDir, kitDir := makeStickDir(t)
	// Tamper kit/kit.json after manifest was written
	if err := os.WriteFile(filepath.Join(kitDir, "kit.json"), []byte(`{"schema":1,"config":{"evil":1}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{handler: func(argv []string) ([]byte, error) {
		t.Errorf("host command should not run when stick check fails: %v", argv)
		return nil, errors.New("must not run")
	}}
	err := Run(t.Context(), Options{
		Top:   repoTop(t),
		Kit:   kitDir,
		Model: "MacBookPro9,2",
		Disk:  "disk0",
		Host:  host,
		Env:   map[string]string{"HAO_STICK": stickDir},
	})
	if CodeOf(err) != ExitIntegrity {
		t.Fatalf("want exit %d, got %d (%v)", ExitIntegrity, CodeOf(err), err)
	}

	// Also refuse HAO_STICK mismatch
	otherKit := t.TempDir()
	err = Run(t.Context(), Options{
		Top:   repoTop(t),
		Kit:   otherKit,
		Model: "MacBookPro9,2",
		Disk:  "disk0",
		Host:  host,
		Env:   map[string]string{"HAO_STICK": stickDir},
	})
	if CodeOf(err) != ExitIntegrity {
		t.Fatalf("want exit %d on HAO_STICK mismatch, got %d (%v)", ExitIntegrity, CodeOf(err), err)
	}
}

func TestResolveAndProofGateExit5(t *testing.T) {
	top := repoTop(t)

	// 1. blank refused with exit 5
	_, err := Resolve(t.Context(), &fakeHost{}, ResolveOptions{Top: top, Profile: "blank", Command: "install"})
	if CodeOf(err) != ExitRefused {
		t.Fatalf("blank: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}

	// 2. unproven model refused without --unproven (exit 5), allowed with --unproven
	_, err = Resolve(t.Context(), &fakeHost{}, ResolveOptions{Top: top, Model: "MacBookPro10,1", Command: "install"})
	if CodeOf(err) != ExitRefused {
		t.Fatalf("unproven MacBookPro10,1: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}

	// 3. proven model MacBookPro9,2 succeeds and resolves recipes
	res, err := Resolve(t.Context(), &fakeHost{}, ResolveOptions{
		Top:      top,
		Model:    "MacBookPro9,2",
		Assembly: "mbp92-26B131",
		Command:  "install",
	})
	if err != nil {
		t.Fatalf("proven mbp92 failed: %v", err)
	}
	if res.TargetName != "mbp92" || res.GoldenBuild != "26B131" || len(res.PlanSteps) == 0 {
		t.Fatalf("unexpected resolved mbp92: target=%q golden=%q steps=%d", res.TargetName, res.GoldenBuild, len(res.PlanSteps))
	}

	// 4. generic profile on Mac requires --unproven
	_, err = Resolve(t.Context(), &fakeHost{}, ResolveOptions{
		Top:     top,
		Profile: "generic",
		Model:   "MacBookPro9,2",
		Command: "install",
	})
	if CodeOf(err) != ExitRefused {
		t.Fatalf("generic on Mac without --unproven: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}
	genRes, err := Resolve(t.Context(), &fakeHost{}, ResolveOptions{
		Top:      top,
		Profile:  "generic",
		Unproven: true,
		Assembly: "generic-26B131",
		Command:  "install",
	})
	if err != nil {
		t.Fatalf("generic with --unproven failed: %v", err)
	}
	if !genRes.IsGeneric || genRes.TargetName != "generic" {
		t.Fatalf("expected generic target, got %+v", genRes)
	}

	// 5. install record + finish manifest round-trip
	rec := BuildInstallRecord(top, "", "", "disk0", res, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	fin, err := BuildFinishManifest(top, res, rec, []byte(`{"kinds":["firmlinks","snapshot"],"system_volume":"11111111-2222-3333-4444-555555555555","firmlinks":[["/Users","Users"]]}`))
	if err != nil {
		t.Fatalf("BuildFinishManifest: %v", err)
	}
	raw, err := EncodeFinish(fin)
	if err != nil {
		t.Fatalf("EncodeFinish: %v", err)
	}
	parsed, err := assemble.ParseFinish(raw)
	if err != nil || parsed.Startup != "opencore" || parsed.System == nil || !parsed.System.Snapshot {
		t.Fatalf("ParseFinish round-trip failed: %v %+v", err, parsed)
	}
}

func TestDiskSafetyRefusalsExit3(t *testing.T) {
	top := repoTop(t)
	cases := []struct {
		name string
		host *fakeHost
	}{
		{"external", diskHost(t, struct {
			internal   bool
			virtual    bool
			size       int64
			rootDev    string
			dfDev      string
			devicePath string
			csr        string
			bootArgs   string
		}{internal: false})},
		{"virtual", diskHost(t, struct {
			internal   bool
			virtual    bool
			size       int64
			rootDev    string
			dfDev      string
			devicePath string
			csr        string
			bootArgs   string
		}{internal: true, virtual: true})},
		{"too-small", diskHost(t, struct {
			internal   bool
			virtual    bool
			size       int64
			rootDev    string
			dfDev      string
			devicePath string
			csr        string
			bootArgs   string
		}{internal: true, size: 10_000_000_000})},
		{"running-system", diskHost(t, struct {
			internal   bool
			virtual    bool
			size       int64
			rootDev    string
			dfDev      string
			devicePath string
			csr        string
			bootArgs   string
		}{internal: true, rootDev: "disk0s1"})},
		{"holds-kit", diskHost(t, struct {
			internal   bool
			virtual    bool
			size       int64
			rootDev    string
			dfDev      string
			devicePath string
			csr        string
			bootArgs   string
		}{internal: true, dfDev: "/dev/disk0s2"})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Run(t.Context(), Options{
				Top:      top,
				Kit:      t.TempDir(),
				Model:    "MacBookPro9,2",
				Assembly: "mbp92-26B131",
				Disk:     "/dev/disk0",
				DryRun:   true,
				Host:     tc.host,
			})
			if CodeOf(err) != ExitDisk {
				t.Fatalf("%s: want exit %d, got %d (%v)", tc.name, ExitDisk, CodeOf(err), err)
			}
		})
	}
}

func TestEnvironmentRefusalsExit5(t *testing.T) {
	hostOK := diskHost(t, struct {
		internal   bool
		virtual    bool
		size       int64
		rootDev    string
		dfDev      string
		devicePath string
		csr        string
		bootArgs   string
	}{internal: true})
	// Non-root
	if err := CheckInstallEnvironment(t.Context(), hostOK, 501, true); CodeOf(err) != ExitRefused {
		t.Fatalf("non-root: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}
	// Root + SIP off + AMFI relaxed -> OK
	if err := CheckInstallEnvironment(t.Context(), hostOK, 0, true); err != nil {
		t.Fatalf("valid recovery env refused: %v", err)
	}
	// SIP on (0x0)
	hostSIPOn := diskHost(t, struct {
		internal   bool
		virtual    bool
		size       int64
		rootDev    string
		dfDev      string
		devicePath string
		csr        string
		bootArgs   string
	}{internal: true, csr: "csr-active-config\t%00%00%00%00"})
	if err := CheckInstallEnvironment(t.Context(), hostSIPOn, 0, true); CodeOf(err) != ExitRefused {
		t.Fatalf("SIP on: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}
	// AMFI not relaxed
	hostAMFI := diskHost(t, struct {
		internal   bool
		virtual    bool
		size       int64
		rootDev    string
		dfDev      string
		devicePath string
		csr        string
		bootArgs   string
	}{internal: true, bootArgs: "boot-args\t-v"})
	if err := CheckInstallEnvironment(t.Context(), hostAMFI, 0, true); CodeOf(err) != ExitRefused {
		t.Fatalf("AMFI strict: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}
}

func TestResumeValidation(t *testing.T) {
	top := repoTop(t)
	host := diskHost(t, struct {
		internal   bool
		virtual    bool
		size       int64
		rootDev    string
		dfDev      string
		devicePath string
		csr        string
		bootArgs   string
	}{internal: true})

	// Non-resumable failed step ("recipes") -> exit 1
	badWork := t.TempDir()
	buildJSON := `{"status":"failed","configuration":{},"steps":[{"name":"layout","complete":true},{"name":"recipes","complete":false}]}`
	if err := os.WriteFile(filepath.Join(badWork, "build.json"), []byte(buildJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Run(t.Context(), Options{
		Top:      top,
		Model:    "MacBookPro9,2",
		Assembly: "mbp92-26B131",
		Disk:     "disk0",
		Resume:   badWork,
		DryRun:   true,
		Host:     host,
	})
	if CodeOf(err) != ExitFailed {
		t.Fatalf("non-resumable step: want exit %d, got %d (%v)", ExitFailed, CodeOf(err), err)
	}

	// Resumable failed step ("cache-build") -> dry-run passes (exit 0)
	okWork := t.TempDir()
	okJSON := `{"status":"failed","configuration":{},"steps":[{"name":"layout","complete":true},{"name":"cache-build","complete":false}]}`
	if err := os.WriteFile(filepath.Join(okWork, "build.json"), []byte(okJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), Options{
		Top:      top,
		Model:    "MacBookPro9,2",
		Assembly: "mbp92-26B131",
		Disk:     "disk0",
		Resume:   okWork,
		DryRun:   true,
		Host:     host,
	})
	if err != nil {
		t.Fatalf("resumable dry-run failed: %v", err)
	}
}

func TestFromBundleChecksAndHappyPath(t *testing.T) {
	top := repoTop(t)
	bdir := t.TempDir()
	res, err := Resolve(t.Context(), &fakeHost{}, ResolveOptions{Top: top, Model: "MacBookPro9,2", Assembly: "mbp92-26B131", Command: "install"})
	if err != nil {
		t.Fatal(err)
	}
	rec := BuildInstallRecord(top, "", "", "", res, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	fin, err := BuildFinishManifest(top, res, rec, nil)
	if err != nil {
		t.Fatal(err)
	}
	finBytes, err := EncodeFinish(fin)
	if err != nil {
		t.Fatal(err)
	}
	finSum := sha256.Sum256(finBytes)
	finHex := hex.EncodeToString(finSum[:])
	imgMeta := strings.Join([]string{
		"format=" + bundle.Format,
		"name=test-img",
		"model=MacBookPro9,2",
		"size=1000000000",
		"min_target_size=1000000000",
		"chunk_size=1048576",
		"sha256.FINISH.json=" + finHex,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(bdir, "IMAGE"), []byte(imgMeta), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bdir, "FINISH.json"), finBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Model mismatch -> exit 5
	if _, _, err := CheckBundle(bdir, &detect.Profile{Model: "MacBookPro11,1"}); CodeOf(err) != ExitRefused {
		t.Fatalf("model mismatch: want exit %d, got %d (%v)", ExitRefused, CodeOf(err), err)
	}

	// 2. Tampered FINISH.json -> exit 4
	if err := os.WriteFile(filepath.Join(bdir, "FINISH.json"), append(bytes.Clone(finBytes), ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckBundle(bdir, res.Profile); CodeOf(err) != ExitIntegrity {
		t.Fatalf("tampered FINISH.json: want exit %d, got %d (%v)", ExitIntegrity, CodeOf(err), err)
	}
	// Restore valid FINISH.json
	if err := os.WriteFile(filepath.Join(bdir, "FINISH.json"), finBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Happy path with faked ssdinstall + faked runner (Finisher bless + record + no-restart)
	tool := filepath.Join(t.TempDir(), "ssdinstall")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	host := diskHost(t, struct {
		internal   bool
		virtual    bool
		size       int64
		rootDev    string
		dfDev      string
		devicePath string
		csr        string
		bootArgs   string
	}{internal: true})
	espDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(espDir, "System/Library/CoreServices"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(espDir, "System/Library/CoreServices/boot.efi"), []byte("oc"), 0o644); err != nil {
		t.Fatal(err)
	}
	rebooted := false
	runner := &fakeRunner{handler: func(c assemble.Call) ([]byte, error) {
		if len(c.Argv) == 0 {
			return nil, nil
		}
		switch c.Argv[0] {
		case tool:
			if c.Out != nil {
				_, _ = c.Out.Write([]byte("STEP write\nPROGRESS write 1048576 1048576\nSTEP verify\nPROGRESS verify 1048576 1048576\nDONE ok\n"))
			}
			return nil, nil
		case "diskutil":
			key := strings.Join(c.Argv, " ")
			switch {
			case key == "diskutil apfs list -plist":
				return plistDict(`<key>Containers</key><array></array>`), nil
			case key == "diskutil list -plist disk0":
				return plistDict(`<key>AllDisksAndPartitions</key><array><dict>
					<key>Partitions</key><array><dict><key>Content</key><string>EFI</string><key>DeviceIdentifier</key><string>disk0s1</string></dict></array>
				</dict></array>`), nil
			case key == "diskutil info -plist disk0s1":
				return plistDict(`<key>MountPoint</key><string>` + espDir + `</string>`), nil
			default:
				return nil, nil
			}
		case "bless":
			return nil, nil
		case "/sbin/reboot":
			rebooted = true
			return nil, nil
		}
		return nil, nil
	}}

	err = Run(t.Context(), Options{
		Top:        top,
		Model:      "MacBookPro9,2",
		Assembly:   "mbp92-26B131",
		FromBundle: bdir,
		Disk:       "/dev/disk0",
		Confirm:    "ERASE",
		SSDInstall: tool,
		NoRestart:  true,
		Host:       host,
		Runner:     runner,
		EUID:       func() int { return 0 },
	})
	if err != nil {
		t.Fatalf("from-bundle happy path failed: %v", err)
	}
	if rebooted {
		t.Fatalf("--no-restart must not call /sbin/reboot")
	}

	// When bless cannot verify a real mounted ESP, Finisher returns blessed=false -> must NOT reboot (safety invariant)
	err = Run(t.Context(), Options{
		Top:        top,
		Model:      "MacBookPro9,2",
		Assembly:   "mbp92-26B131",
		FromBundle: bdir,
		Disk:       "/dev/disk0",
		Confirm:    "ERASE",
		SSDInstall: tool,
		NoRestart:  false,
		Host:       host,
		Runner:     runner,
		EUID:       func() int { return 0 },
		WaitKey:    func(int) bool { return false },
	})
	if err != nil {
		t.Fatalf("from-bundle unblessed path failed: %v", err)
	}
	if rebooted {
		t.Fatalf("must not reboot when startup disk was not blessed")
	}

	// Verify firmware startup (blessed=true): key press cancels reboot, no key calls /sbin/reboot
	genRes, err := Resolve(t.Context(), &fakeHost{}, ResolveOptions{Top: top, Profile: "generic", Unproven: true, Assembly: "generic-26B131", Command: "install"})
	if err != nil {
		t.Fatal(err)
	}
	genFin, err := BuildFinishManifest(top, genRes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	genFinBytes, err := EncodeFinish(genFin)
	if err != nil {
		t.Fatal(err)
	}
	genSum := sha256.Sum256(genFinBytes)
	gbdir := t.TempDir()
	_ = os.WriteFile(filepath.Join(gbdir, "IMAGE"), []byte("format=ssdstream1\nname=gen\nsize=1000000000\nmin_target_size=1000000000\nchunk_size=1048576\nsha256.FINISH.json="+hex.EncodeToString(genSum[:])+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gbdir, "FINISH.json"), genFinBytes, 0o644)

	// Key pressed during countdown -> cancels reboot
	err = Run(t.Context(), Options{
		Top: top, Profile: "generic", Unproven: true, Assembly: "generic-26B131",
		FromBundle: gbdir, Disk: "/dev/disk0", Confirm: "ERASE", SSDInstall: tool,
		Host: host, Runner: runner, EUID: func() int { return 0 },
		WaitKey: func(int) bool { return true },
	})
	if err != nil || rebooted {
		t.Fatalf("key-cancelled countdown: err=%v rebooted=%v", err, rebooted)
	}

	// No key pressed -> calls /sbin/reboot
	err = Run(t.Context(), Options{
		Top: top, Profile: "generic", Unproven: true, Assembly: "generic-26B131",
		FromBundle: gbdir, Disk: "/dev/disk0", Confirm: "ERASE", SSDInstall: tool,
		Host: host, Runner: runner, EUID: func() int { return 0 },
		WaitKey: func(int) bool { return false },
	})
	if err != nil || !rebooted {
		t.Fatalf("expected /sbin/reboot when blessed and no key pressed: err=%v rebooted=%v", err, rebooted)
	}
}

func TestEnsureOwnership(t *testing.T) {
	dir := t.TempDir()
	uid := 99
	called := false
	host := &fakeHost{handler: func(argv []string) ([]byte, error) {
		if len(argv) >= 2 && argv[0] == "diskutil" && argv[1] == "enableOwnership" {
			called = true
			uid = 0
			return nil, nil
		}
		return nil, errors.New("unexpected")
	}}
	enabled, err := EnsureOwnership(t.Context(), host, dir, 0, func(string) (int, error) { return uid, nil })
	if err != nil || !enabled || !called {
		t.Fatalf("EnsureOwnership: enabled=%v called=%v err=%v", enabled, called, err)
	}
}
