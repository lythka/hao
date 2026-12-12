package efi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"howett.net/plist"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

// QEMURow is the made-on-mac input row name for the QEMU OVMF OpenCore reference tree.
const QEMURow = producer.EFIQEMURowName

// QEMUConfig configures MakeQEMUReference (Go replacement for release/unpack/qemu-reference).
type QEMUConfig struct {
	Out        string // destination directory (created atomically; skips if already present and valid)
	OpenCore   string // row opencore_release (OpenCore RELEASE zip)
	OCLPSource string // row oclp_source (oclp-source.tar or .tar.gz)
	HFSPlus    string // row ocbinarydata_hfsplus (HfsPlus.efi)
	VirtualSMC string // row virtualsmc_release (VirtualSMC RELEASE zip)
	ConfigPath string // EFI/OC/config.plist (default: <top>/release/unpack/qemu-reference.plist)
}

var qemuOpenCoreFiles = map[string]string{
	"EFI/BOOT/BOOTx64.efi":        "X64/EFI/BOOT/BOOTx64.efi",
	"EFI/BOOT/.contentVisibility": "X64/EFI/BOOT/.contentVisibility",
	"EFI/OC/OpenCore.efi":         "X64/EFI/OC/OpenCore.efi",
	"EFI/OC/Drivers/OpenRuntime.efi": "X64/EFI/OC/Drivers/OpenRuntime.efi",
}

var qemuOCLPFiles = map[string]string{
	"EFI/OC/Drivers/apfs_aligned.efi": "payloads/Drivers/apfs_aligned.efi",
}

var qemuOCLPKexts = map[string]string{
	"AppleIntelCPUPowerManagement.kext":       "payloads/Kexts/Misc/AppleIntelCPUPowerManagement-v1.0.0.zip",
	"AppleIntelCPUPowerManagementClient.kext": "payloads/Kexts/Misc/AppleIntelCPUPowerManagementClient-v1.0.0.zip",
	"Lilu.kext":                               "payloads/Kexts/Acidanthera/Lilu-v1.7.2-RELEASE.zip",
}

var qemuIdentityKeys = []string{"SystemSerialNumber", "MLB", "SystemUUID", "ROM"}

// MakeQEMUReference builds the deterministic qemu_reference_efi OpenCore directory tree
// from the pinned OpenCore, OCLP source, HfsPlus, and VirtualSMC downloads without Python.
func MakeQEMUReference(ctx context.Context, rep *work.Report, cfg QEMUConfig) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if cfg.Out == "" || cfg.OpenCore == "" || cfg.OCLPSource == "" || cfg.HFSPlus == "" || cfg.VirtualSMC == "" || cfg.ConfigPath == "" {
		return errors.New("qemu-reference: missing required input path")
	}
	if _, err := os.Stat(cfg.Out); err == nil {
		return nil // already in place
	}
	if rep != nil {
		rep.Phase("assembling QEMU OpenCore tree", 0)
	}

	configBytes, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		return fmt.Errorf("qemu-reference: read config %s: %w", cfg.ConfigPath, err)
	}
	if bad, err := qemuConfigIdentity(configBytes); err != nil {
		return fmt.Errorf("qemu-reference: parse config %s: %w", cfg.ConfigPath, err)
	} else if len(bad) > 0 {
		return fmt.Errorf("qemu-reference: %s carries a machine identity (%s)", cfg.ConfigPath, strings.Join(bad, ", "))
	}

	hfsBytes, err := os.ReadFile(cfg.HFSPlus)
	if err != nil {
		return fmt.Errorf("qemu-reference: read HfsPlus: %w", err)
	}
	files := map[string][]byte{
		"EFI/OC/config.plist":        configBytes,
		"EFI/OC/Drivers/HfsPlus.efi": hfsBytes,
	}

	// 1. OpenCore RELEASE zip
	ocZip, err := zip.OpenReader(cfg.OpenCore)
	if err != nil {
		return fmt.Errorf("qemu-reference: open OpenCore zip: %w", err)
	}
	defer ocZip.Close()
	ocByName := map[string]*zip.File{}
	for _, f := range ocZip.File {
		ocByName[f.Name] = f
	}
	for rel, member := range qemuOpenCoreFiles {
		zf := ocByName[member]
		if zf == nil {
			return fmt.Errorf("qemu-reference: %s has no %s", cfg.OpenCore, member)
		}
		data, err := readZipFile(zf)
		if err != nil {
			return fmt.Errorf("qemu-reference: read %s: %w", member, err)
		}
		files[rel] = data
	}

	// 2. OCLP source tar (plain tar or tar.gz)
	wantTar := map[string]bool{}
	for _, member := range qemuOCLPFiles {
		wantTar[member] = true
	}
	for _, member := range qemuOCLPKexts {
		wantTar[member] = true
	}
	tarMembers, err := readTarMembers(cfg.OCLPSource, wantTar)
	if err != nil {
		return fmt.Errorf("qemu-reference: read OCLP source: %w", err)
	}
	for rel, member := range qemuOCLPFiles {
		data, ok := tarMembers[member]
		if !ok {
			return fmt.Errorf("qemu-reference: %s has no %s", cfg.OCLPSource, member)
		}
		files[rel] = data
	}
	for bundle, member := range qemuOCLPKexts {
		raw, ok := tarMembers[member]
		if !ok {
			return fmt.Errorf("qemu-reference: %s has no %s", cfg.OCLPSource, member)
		}
		zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			return fmt.Errorf("qemu-reference: open %s: %w", member, err)
		}
		kextFiles, err := extractKextFromZip(zr, bundle, member)
		if err != nil {
			return err
		}
		for rel, data := range kextFiles {
			files["EFI/OC/Kexts/"+bundle+"/"+rel] = data
		}
	}

	// 3. VirtualSMC RELEASE zip
	vsmcZip, err := zip.OpenReader(cfg.VirtualSMC)
	if err != nil {
		return fmt.Errorf("qemu-reference: open VirtualSMC zip: %w", err)
	}
	defer vsmcZip.Close()
	vsmcFiles, err := extractKextFromZip(&vsmcZip.Reader, "VirtualSMC.kext", filepath.Base(cfg.VirtualSMC))
	if err != nil {
		return err
	}
	for rel, data := range vsmcFiles {
		files["EFI/OC/Kexts/VirtualSMC.kext/"+rel] = data
	}

	// 4. Write deterministically into Out.partial (0755 dirs, 0644 files) then atomically rename
	if err := os.MkdirAll(filepath.Dir(cfg.Out), 0o755); err != nil {
		return err
	}
	partial := cfg.Out + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	defer os.RemoveAll(partial)
	if err := os.MkdirAll(partial, 0o755); err != nil {
		return err
	}

	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, rel)
	}
	slices.Sort(names)

	fileHashes := make(map[string]string, len(names))
	for _, rel := range names {
		data := files[rel]
		dst := filepath.Join(partial, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return err
		}
		fileHashes[rel] = sha256Hex(data)
	}
	// Normalize permissions on all directories and files.
	if err := filepath.Walk(partial, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return os.Chmod(p, 0o644)
	}); err != nil {
		return err
	}

	ocSHA, err := sha256Path(cfg.OpenCore)
	if err != nil {
		return err
	}
	oclpSHA, err := sha256Path(cfg.OCLPSource)
	if err != nil {
		return err
	}
	vsmcSHA, err := sha256Path(cfg.VirtualSMC)
	if err != nil {
		return err
	}
	record := map[string]any{
		"schema":   1,
		"row":      QEMURow,
		"producer": "internal/install/efi.MakeQEMUReference",
		"inputs": map[string]string{
			"opencore_release":     ocSHA,
			"oclp_source":          oclpSHA,
			"ocbinarydata_hfsplus": sha256Hex(hfsBytes),
			"virtualsmc_release":   vsmcSHA,
			"config":               sha256Hex(configBytes),
		},
		"files": fileHashes,
	}
	raw, err := json.MarshalIndent(record, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(partial, "build.json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(partial, cfg.Out)
}

func qemuConfigIdentity(data []byte) ([]string, error) {
	var doc map[string]any
	if _, err := plist.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	pi, _ := doc["PlatformInfo"].(map[string]any)
	gen, _ := pi["Generic"].(map[string]any)
	if gen == nil {
		return nil, nil
	}
	var bad []string
	for _, k := range qemuIdentityKeys {
		v, ok := gen[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if x != "" {
				bad = append(bad, k)
			}
		case []byte:
			for _, b := range x {
				if b != 0 {
					bad = append(bad, k)
					break
				}
			}
		default:
			bad = append(bad, k)
		}
	}
	return bad, nil
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func extractKextFromZip(zr *zip.Reader, bundle, where string) (map[string][]byte, error) {
	rootSet := map[string]bool{}
	needle := bundle + "/"
	for _, f := range zr.File {
		n := f.Name
		if strings.HasPrefix(n, "__MACOSX/") || strings.Contains(n, ".dSYM/") {
			continue
		}
		if idx := strings.Index(n, needle); idx >= 0 {
			rootSet[n[:idx+len(bundle)]] = true
		}
	}
	if len(rootSet) != 1 {
		return nil, fmt.Errorf("qemu-reference: %s: expected one %s, found %d", where, bundle, len(rootSet))
	}
	var root string
	for k := range rootSet {
		root = k + "/"
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, root) || strings.HasSuffix(f.Name, "/") {
			continue
		}
		data, err := readZipFile(f)
		if err != nil {
			return nil, fmt.Errorf("qemu-reference: read %s from %s: %w", f.Name, where, err)
		}
		out[strings.TrimPrefix(f.Name, root)] = data
	}
	return out, nil
}

func readTarMembers(path string, want map[string]bool) (map[string][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	var magic [2]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	tr := tar.NewReader(r)
	out := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if want[name] {
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			out[name] = data
			if len(out) == len(want) {
				break
			}
		}
	}
	return out, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha256Path(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
