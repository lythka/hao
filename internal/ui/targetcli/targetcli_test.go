package targetcli_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hiddeco/sshsig"
	"golang.org/x/crypto/ssh"

	"github.com/lythka/hao/internal/ui/targetcli"
	"github.com/lythka/hao/internal/plan/trust"
	"github.com/lythka/hao/internal/engine/delta"
)

func makeDefsBytes(build string, version int, body string) []byte {
	sum := sha256.Sum256([]byte(body))
	return []byte(fmt.Sprintf("hao-defs 1 build=%s version=%d\nsha256 %s\n%s", build, version, hex.EncodeToString(sum[:]), body))
}

func makeTestKeysAndSign(t *testing.T, data []byte, namespace string) (trust.Keys, []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := sshsig.Sign(bytes.NewReader(data), signer, sshsig.HashSHA512, namespace)
	if err != nil {
		t.Fatal(err)
	}
	armored := sshsig.Armor(sig)
	keys := trust.Keys{
		string(sshPub.Marshal()): {Fingerprint: ssh.FingerprintSHA256(sshPub)},
	}
	return keys, armored
}

func TestGatherAndFormatStatus(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	defsDir := t.TempDir()
	baseDefs := t.TempDir()
	launcher := filepath.Join(t.TempDir(), "hao-launcher")
	_ = os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755)

	_ = os.WriteFile(filepath.Join(stateDir, "install-record.json"),
		[]byte(`{"date":"2026-12-10","release":"v0.1.0","packs":["base","intel-hd4000"]}`), 0o644)
	_ = os.WriteFile(filepath.Join(stateDir, "sample.aot"), []byte("aot"), 0o644)
	_ = os.WriteFile(filepath.Join(stateDir, "auto-aot.done"), []byte("r87"), 0o644)
	_ = os.WriteFile(filepath.Join(baseDefs, "26B131-1.haodefs"), makeDefsBytes("26B131", 1, "row1\n"), 0o644)

	// Write a valid delta ledger in stateDir/deltas/system.delta.json.
	led := delta.NewLedger("26B131", "25G342", "MacBookPro9,2")
	_ = led.Record(delta.PartSystem, delta.Entry{
		Path:   "usr/lib/libhd4000-planes.dylib",
		Verb:   delta.VerbAdded,
		Patch:  "hd4000-planes",
		Status: delta.StatusTested,
		SHA256: strings.Repeat("a", 64),
		Origin: &delta.Origin{Kind: "hao"},
	})
	if _, err := led.WriteAll(filepath.Join(stateDir, "deltas")); err != nil {
		t.Fatalf("WriteAll deltas: %v", err)
	}

	fakeRun := func(_ context.Context, name string, args ...string) (string, error) {
		key := name + " " + strings.Join(args, " ")
		switch key {
		case "sw_vers -productVersion":
			return "27.0", nil
		case "sw_vers -buildVersion":
			return "26B131", nil
		case "sysctl -n hw.model":
			return "MacBookPro9,2", nil
		case "sysctl -n machdep.cpu.brand_string":
			return "Intel Core i5", nil
		case "sysctl -n hw.memsize":
			return "17179869184", nil
		case "csrutil status":
			return "System Integrity Protection status: disabled.", nil
		case "nvram boot-args":
			return "boot-args\t-v auxKCAtBoot=false", nil
		default:
			return "", errors.New("not running")
		}
	}

	info := targetcli.GatherStatus(ctx, targetcli.StatusOptions{
		ReleaseLabel: "v0.1.0",
		StateDir:     stateDir,
		DefsDir:      defsDir,
		BaselineDefs: baseDefs,
		Launcher:     launcher,
		Run:          fakeRun,
	})
	if info.Where != "installed" || info.MacOS != "27.0 (26B131)" || info.DeltaParts["system"] != 1 {
		t.Fatalf("unexpected StatusInfo: %+v", info)
	}
	if !strings.Contains(info.AOT, "1 caches") || !strings.Contains(info.Definitions, "26B131 v1 (baseline)") {
		t.Fatalf("unexpected AOT/Definitions summary: aot=%q defs=%q", info.AOT, info.Definitions)
	}

	var plainBuf, jsonBuf bytes.Buffer
	if err := targetcli.FormatStatus(&plainBuf, info, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainBuf.String(), "Delta parts  system=1") {
		t.Fatalf("missing Delta parts in plain status:\n%s", plainBuf.String())
	}
	if err := targetcli.FormatStatus(&jsonBuf, info, true); err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	if err := json.Unmarshal(jsonBuf.Bytes(), &ev); err != nil || ev["ev"] != "status" {
		t.Fatalf("unexpected JSON status event: %s", jsonBuf.String())
	}
}

func TestBuildRunArgv(t *testing.T) {
	argv, note := targetcli.BuildRunArgv(targetcli.RunOptions{
		Verbose:       2,
		Interp:        true,
		Stats:         true,
		AllowUnsigned: true,
		Launcher:      "/usr/libexec/hao",
		EUID:          501,
	}, "/usr/bin/foo", []string{"--bar"})
	want := "/usr/libexec/hao -vv --interp --stats --allow-unsigned /usr/bin/foo --bar"
	if strings.Join(argv, " ") != want || note != "" {
		t.Fatalf("got argv=%q note=%q, want %q", strings.Join(argv, " "), note, want)
	}

	// Under sudo (euid == 0), -v is dropped with a warning note.
	argvRoot, noteRoot := targetcli.BuildRunArgv(targetcli.RunOptions{
		Verbose:  1,
		Stats:    true,
		Launcher: "/usr/libexec/hao",
		EUID:     0,
	}, "/usr/bin/foo", nil)
	if strings.Contains(strings.Join(argvRoot, " "), "-v") || noteRoot == "" {
		t.Fatalf("expected -v dropped with note under root: argv=%v note=%q", argvRoot, noteRoot)
	}
}

func TestRunAOT(t *testing.T) {
	ctx := context.Background()
	cacheDir := t.TempDir()
	launcher := filepath.Join(t.TempDir(), "hao")
	_ = os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(cacheDir, "prog1.aot"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(cacheDir, "auto-aot.done"), []byte("r87"), 0o644)

	fakeRun := func(_ context.Context, name string, args ...string) (string, error) {
		if name == launcher && len(args) >= 2 && args[1] == "--check" {
			return "hao-aot: 12 valid, 1 missing, 2 stale, 0 not checkable, 0 listed but not present\n", nil
		}
		if name == launcher {
			return "hao-aot: 3 programs cached, 12 already valid, 0 failed, 0 listed but not present\n", nil
		}
		return "", errors.New("not running")
	}

	// Status works non-root.
	var out bytes.Buffer
	res, err := targetcli.RunAOT(ctx, targetcli.AOTOptions{
		Status:   true,
		CacheDir: cacheDir,
		Launcher: launcher,
		EUID:     501,
		Run:      fakeRun,
	}, &out)
	if err != nil || res.Valid != 12 || res.Missing != 1 || res.Stale != 2 || res.JobState != "done" {
		t.Fatalf("AOT status failed: res=%+v err=%v", res, err)
	}

	// Build refused without root.
	if _, err := targetcli.RunAOT(ctx, targetcli.AOTOptions{
		CacheDir: cacheDir,
		Launcher: launcher,
		EUID:     501,
		Run:      fakeRun,
	}, nil); !errors.Is(err, targetcli.ErrNeedRoot) {
		t.Fatalf("expected ErrNeedRoot for non-root build, got %v", err)
	}

	// Clear removes .aot and marker as root.
	clr, err := targetcli.RunAOT(ctx, targetcli.AOTOptions{
		Clear:    true,
		CacheDir: cacheDir,
		Launcher: launcher,
		EUID:     0,
		Run:      fakeRun,
	}, &out)
	if err != nil || clr.Removed != 1 {
		t.Fatalf("AOT clear failed: res=%+v err=%v", clr, err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "auto-aot.done")); !os.IsNotExist(err) {
		t.Fatalf("expected auto-aot.done removed")
	}
}

func TestVerifyRootDeltaAndLegacyManifests(t *testing.T) {
	ctx := context.Background()

	// 1. Delta mode (with stock.json Zero Unexplained Diffs check).
	root := t.TempDir()
	stock, err := delta.SnapshotRoot(ctx, delta.PartSystem, "26B131", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("hd4000-dylib-bytes")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	targetAbs := filepath.Join(root, "usr", "lib", "libhd4000-planes.dylib")
	_ = os.MkdirAll(filepath.Dir(targetAbs), 0o755)
	_ = os.WriteFile(targetAbs, payload, 0o755)

	led := delta.NewLedger("26B131", "25G342", "MacBookPro9,2")
	led.AttachStock(stock)
	_ = led.Record(delta.PartSystem, delta.Entry{
		Path:   "usr/lib/libhd4000-planes.dylib",
		Verb:   delta.VerbAdded,
		Patch:  "hd4000-planes",
		Status: delta.StatusTested,
		SHA256: hexSum,
		Origin: &delta.Origin{Kind: "hao"},
	})
	stateDir := t.TempDir()
	deltasDir := filepath.Join(stateDir, "deltas")
	if _, err := led.WriteAll(deltasDir); err != nil {
		t.Fatal(err)
	}
	if err := stock.WriteStockFile(filepath.Join(deltasDir, "system.stock.json")); err != nil {
		t.Fatal(err)
	}

	vr, err := targetcli.VerifyRoot(ctx, targetcli.VerifyOptions{Root: root, StateDir: stateDir})
	if err != nil || vr.Mode != "delta" || len(vr.Problems) != 0 || vr.OK != 1 {
		t.Fatalf("VerifyRoot(delta) failed: vr=%+v err=%v", vr, err)
	}

	// Introduce an unexplained stray file and confirm VerifyRoot catches it.
	_ = os.WriteFile(filepath.Join(root, "stray.txt"), []byte("unexplained"), 0o644)
	vrDrift, err := targetcli.VerifyRoot(ctx, targetcli.VerifyOptions{Root: root, StateDir: stateDir})
	if err != nil || len(vrDrift.Problems) != 1 || vrDrift.Problems[0].Path != "stray.txt" {
		t.Fatalf("expected stray.txt drift problem, got vr=%+v err=%v", vrDrift, err)
	}

	// 2. Legacy manifest mode (seed handling + symlink traversal refusal).
	legRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(legRoot, "usr", "lib"), 0o755)
	_ = os.WriteFile(filepath.Join(legRoot, "usr", "lib", "seed.plist"), []byte("mutated-by-macos"), 0o644)
	manPath := filepath.Join(t.TempDir(), "manifest.json")
	_ = os.WriteFile(manPath, []byte(`{
		"format": 1,
		"pack": "base",
		"files": {
			"usr/lib/seed.plist": {"sha256": "`+strings.Repeat("0", 64)+`", "content": "seed", "reason": "macOS rewrites it"},
			"../escape.txt": {"sha256": "`+strings.Repeat("1", 64)+`"}
		}
	}`), 0o644)
	vrLeg, err := targetcli.VerifyRoot(ctx, targetcli.VerifyOptions{Root: legRoot, Sources: []string{manPath}})
	if err != nil || vrLeg.Mode != "manifests" || vrLeg.OK != 1 || vrLeg.Seeded != 1 || len(vrLeg.Problems) != 1 || vrLeg.Problems[0].Problem != "outside" {
		t.Fatalf("unexpected legacy verify result: vr=%+v err=%v", vrLeg, err)
	}
}

func TestDefsParseSignedUpgradeAndRevert(t *testing.T) {
	ctx := context.Background()
	defsDir := t.TempDir()
	srcDir := t.TempDir()

	v1 := makeDefsBytes("26B131", 1, "swift-walk v1\n")
	v2 := makeDefsBytes("26B131", 2, "swift-walk v2\n")
	keys, sigV1 := makeTestKeysAndSign(t, v1, trust.NamespaceDefinitions)
	_, badNsSig := makeTestKeysAndSign(t, v1, trust.Namespace) // wrong namespace!

	v1Path := filepath.Join(srcDir, "v1.haodefs")
	_ = os.WriteFile(v1Path, v1, 0o644)
	_ = os.WriteFile(v1Path+".bad.sig", badNsSig, 0o644)
	_ = os.WriteFile(v1Path+".sig", sigV1, 0o644)

	// Wrong namespace (hao-release instead of hao-definitions) must be refused!
	if _, err := targetcli.InstallDefsFromFile(ctx, targetcli.UpgradeOptions{
		FromFile: v1Path,
		SigFile:  v1Path + ".bad.sig",
		DefsDir:  defsDir,
		OSBuild:  "26B131",
		Keys:     keys,
		Launcher: "/nonexistent",
		EUID:     0,
	}); err == nil {
		t.Fatalf("expected hao-release signature to be rejected for hao-definitions")
	}

	// Valid v1 install succeeds.
	h1, err := targetcli.InstallDefsFromFile(ctx, targetcli.UpgradeOptions{
		FromFile: v1Path,
		DefsDir:  defsDir,
		OSBuild:  "26B131",
		Keys:     keys,
		Launcher: "/nonexistent",
		EUID:     0,
	})
	if err != nil || h1.Version != 1 || filepath.Base(h1.Path) != "26B131-1.haodefs" {
		t.Fatalf("install v1 failed: h=%+v err=%v", h1, err)
	}

	// Sign v2 with the same trusted key (by re-signing with a new pair for v2 check).
	keys2, sigV2 := makeTestKeysAndSign(t, v2, trust.NamespaceDefinitions)
	v2Path := filepath.Join(srcDir, "v2.haodefs")
	_ = os.WriteFile(v2Path, v2, 0o644)
	_ = os.WriteFile(v2Path+".sig", sigV2, 0o644)

	// Fake launcher verifying --defs-check is called.
	fakeLauncher := filepath.Join(t.TempDir(), "hao")
	_ = os.WriteFile(fakeLauncher, []byte("#!/bin/sh\n"), 0o755)
	defsChecked := false
	h2, err := targetcli.InstallDefsFromFile(ctx, targetcli.UpgradeOptions{
		FromFile: v2Path,
		DefsDir:  defsDir,
		OSBuild:  "26B131",
		Keys:     keys2,
		Launcher: fakeLauncher,
		EUID:     0,
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			if name == fakeLauncher && len(args) >= 1 && args[0] == "--defs-check" {
				defsChecked = true
				return "", nil
			}
			return "", nil
		},
	})
	if err != nil || !defsChecked || h2.Version != 2 {
		t.Fatalf("upgrade to v2 failed: h=%+v checked=%v err=%v", h2, defsChecked, err)
	}
	st := targetcli.InspectDefs(defsDir, "", "26B131")
	if st.Active == nil || st.Active.Version != 2 || st.Previous == nil || st.Previous.Version != 1 {
		t.Fatalf("unexpected InspectDefs after upgrade: %+v", st)
	}

	// Revert restores v1!
	rev, err := targetcli.InstallDefsFromFile(ctx, targetcli.UpgradeOptions{
		Revert:  true,
		DefsDir: defsDir,
		OSBuild: "26B131",
		EUID:    0,
	})
	if err != nil || rev == nil || rev.Version != 1 {
		t.Fatalf("revert to v1 failed: rev=%+v err=%v", rev, err)
	}
}
