package opencore

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/lythka/hao/core/plist"
)

const (
	genericProduct = "iMac20,1"
	smcKext        = "VirtualSMC.kext"
	liluZip        = "payloads/Kexts/Acidanthera/Lilu-v1.7.2-RELEASE.zip"
	cryptexFixup   = "payloads/Kexts/Acidanthera/CryptexFixup-v1.0.5-RELEASE.zip"
	forceAVXArg    = "-crypt_force_avx"
	serialAlnum    = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
)

// Generic applies patches/opencore-generic/src/generic.py in place on ESP: quirks from REFERENCE,
// VirtualSMC.kext from REFERENCE, pinned Lilu.kext and CryptexFixup.kext from OCLP_TAR, -crypt_force_avx,
// and SMBIOS iMac20,1 with a generated identity when absent.
func Generic(esp, refRoot *os.Root, oclpTar string) (string, error) {
	return genericTo(esp, esp, refRoot, oclpTar)
}

func genericTo(espIn, stageOut, refRoot *os.Root, oclpTar string) (string, error) {
	cfgBytes, err := espIn.ReadFile(Config)
	if err != nil {
		return "", err
	}
	v, _, err := plist.ReadPlist(cfgBytes)
	if err != nil {
		return "", err
	}
	cfg, ok := v.(*plist.PlistDict)
	if !ok {
		return "", errors.New("opencore-generic: config is not a dictionary")
	}
	refBytes, err := refRoot.ReadFile(Config)
	if err != nil {
		return "", err
	}
	rv, _, err := plist.ReadPlist(refBytes)
	if err != nil {
		return "", err
	}
	ref, ok := rv.(*plist.PlistDict)
	if !ok {
		return "", errors.New("opencore-generic: reference config is not a dictionary")
	}

	var changedParts []string
	for _, sec := range []string{"Booter", "Kernel", "UEFI"} {
		haveSec, err := child(cfg, sec)
		if err != nil {
			return "", err
		}
		haveQ, err := child(haveSec, "Quirks")
		if err != nil {
			return "", err
		}
		refSec, ok := ref.Get(sec)
		if !ok {
			continue
		}
		refDict, _ := refSec.(*plist.PlistDict)
		if refDict == nil {
			continue
		}
		refQVal, _ := refDict.Get("Quirks")
		refQ, _ := refQVal.(*plist.PlistDict)
		if refQ == nil {
			continue
		}
		var names []string
		for _, k := range refQ.Keys {
			val, _ := refQ.Get(k)
			if !quirkOn(val) {
				continue
			}
			cur, exists := haveQ.Get(k)
			if exists && !plistEqual(cur, val) {
				haveQ.Set(k, val)
				names = append(names, k)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			changedParts = append(changedParts, fmt.Sprintf("%s %s", sec, strings.Join(names, ", ")))
		}
	}

	if err := addVirtualSMC(cfg, stageOut, ref, refRoot); err != nil {
		return "", err
	}
	if err := extractOCLPKext(stageOut, oclpTar, liluZip, "Lilu.kext"); err != nil {
		return "", err
	}
	if err := addCryptexFixup(cfg, stageOut, oclpTar); err != nil {
		return "", err
	}
	if err := appendForceAVX(cfg); err != nil {
		return "", err
	}
	fresh, err := applyGenericPlatform(cfg)
	if err != nil {
		return "", err
	}
	out, err := plist.WritePlist(cfg, false)
	if err != nil {
		return "", err
	}
	if err := stageOut.MkdirAll(path.Dir(Config), 0o755); err != nil {
		return "", err
	}
	if err := writeRootFile(stageOut, Config, out); err != nil {
		return "", err
	}
	idState := "identity kept"
	if fresh {
		idState = "new identity"
	}
	qText := "none needed"
	if len(changedParts) > 0 {
		qText = strings.Join(changedParts, "; ")
	}
	return fmt.Sprintf("opencore-generic: SMBIOS %s (%s), VirtualSMC and CryptexFixup after Lilu, %s, quirks set: %s",
		genericProduct, idState, forceAVXArg, qText), nil
}

func quirkOn(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x > 0
	case uint64:
		return x > 0
	}
	return false
}

func plistEqual(a, b any) bool {
	ba, ea := plist.WritePlist(a, false)
	bb, eb := plist.WritePlist(b, false)
	return ea == nil && eb == nil && bytes.Equal(ba, bb)
}

func kernelAdd(cfg *plist.PlistDict) (*plist.PlistArray, error) {
	k, err := child(cfg, "Kernel")
	if err != nil {
		return nil, err
	}
	v, ok := k.Get("Add")
	if !ok {
		return nil, errors.New("opencore-generic: config lacks Kernel.Add")
	}
	arr, ok := v.(*plist.PlistArray)
	if !ok {
		return nil, errors.New("opencore-generic: Kernel.Add is not an array")
	}
	return arr, nil
}

func kextIndex(arr *plist.PlistArray, bundle string) int {
	for i, item := range arr.Items {
		if d, ok := item.(*plist.PlistDict); ok {
			if bp, _ := d.Get("BundlePath"); bp == bundle {
				return i
			}
		}
	}
	return -1
}

func addVirtualSMC(cfg *plist.PlistDict, esp *os.Root, ref *plist.PlistDict, refRoot *os.Root) error {
	add, err := kernelAdd(cfg)
	if err != nil {
		return err
	}
	if kextIndex(add, "Lilu.kext") < 0 {
		return errors.New("opencore-generic: the config loads no Lilu.kext; VirtualSMC needs it")
	}
	refAdd, err := kernelAdd(ref)
	if err != nil {
		return err
	}
	var entry *plist.PlistDict
	for _, item := range refAdd.Items {
		if d, ok := item.(*plist.PlistDict); ok {
			if bp, _ := d.Get("BundlePath"); bp == smcKext {
				if entry != nil {
					return errors.New("opencore-generic: multiple VirtualSMC entries in reference config")
				}
				entry = cloneDict(d)
			}
		}
	}
	if entry == nil {
		return errors.New("opencore-generic: reference config lacks VirtualSMC.kext")
	}
	entry.Set("Enabled", true)
	dest := path.Join(kextDir, smcKext)
	_ = esp.RemoveAll(dest)
	if err := copyBundle(refRoot, esp, dest, dest, 0); err != nil {
		return err
	}
	insertAfterLilu(add, smcKext, entry)
	return nil
}

func addCryptexFixup(cfg *plist.PlistDict, esp *os.Root, oclpTar string) error {
	if err := extractOCLPKext(esp, oclpTar, cryptexFixup, "CryptexFixup.kext"); err != nil {
		return err
	}
	add, err := kernelAdd(cfg)
	if err != nil {
		return err
	}
	entry := new(plist.PlistDict)
	entry.Set("Arch", "x86_64")
	entry.Set("BundlePath", "CryptexFixup.kext")
	entry.Set("Comment", "CryptexFixup")
	entry.Set("Enabled", true)
	entry.Set("ExecutablePath", "Contents/MacOS/CryptexFixup")
	entry.Set("MaxKernel", "")
	entry.Set("MinKernel", "20.0.0")
	entry.Set("PlistPath", "Contents/Info.plist")
	insertAfterLilu(add, "CryptexFixup.kext", entry)
	return nil
}

func insertAfterLilu(add *plist.PlistArray, bundle string, entry *plist.PlistDict) {
	kept := make([]any, 0, len(add.Items)+1)
	for _, item := range add.Items {
		if d, ok := item.(*plist.PlistDict); ok {
			if bp, _ := d.Get("BundlePath"); bp == bundle {
				continue
			}
		}
		kept = append(kept, item)
	}
	add.Items = kept
	idx := kextIndex(add, "Lilu.kext")
	add.Items = slices.Insert(add.Items, idx+1, any(entry))
}

func extractOCLPKext(esp *os.Root, oclpTar, zipPath, bundle string) error {
	f, err := os.Open(oclpTar)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var zipBytes []byte
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if strings.TrimPrefix(hdr.Name, "./") == zipPath {
			zipBytes, err = io.ReadAll(tr)
			if err != nil {
				return err
			}
			break
		}
	}
	if zipBytes == nil {
		return fmt.Errorf("opencore-generic: %s is not in the OCLP source", zipPath)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return err
	}
	var prefixes []string
	seen := map[string]bool{}
	for _, zf := range zr.File {
		name := path.Clean(zf.Name)
		if strings.Contains(name, "dSYM") || strings.HasPrefix(name, "__MACOSX") {
			continue
		}
		parts := strings.Split(name, "/")
		for i, p := range parts {
			if p == bundle {
				pref := strings.Join(parts[:i+1], "/")
				if !seen[pref] {
					seen[pref] = true
					prefixes = append(prefixes, pref)
				}
				break
			}
		}
	}
	if len(prefixes) != 1 {
		return fmt.Errorf("opencore-generic: expected one %s in the payload, found %d", bundle, len(prefixes))
	}
	prefix := prefixes[0]
	dest := path.Join(kextDir, bundle)
	_ = esp.RemoveAll(dest)
	if err := esp.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for _, zf := range zr.File {
		name := path.Clean(zf.Name)
		if name != prefix && !strings.HasPrefix(name, prefix+"/") {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(name, prefix), "/")
		if rel == "" {
			continue
		}
		if !fs.ValidPath(rel) {
			return fmt.Errorf("opencore-generic: invalid path %q in %s", rel, zipPath)
		}
		outPath := path.Join(dest, rel)
		if zf.FileInfo().IsDir() {
			if err := esp.MkdirAll(outPath, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := esp.MkdirAll(path.Dir(outPath), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return err
		}
		if err := writeRootFile(esp, outPath, data); err != nil {
			return err
		}
	}
	return nil
}

func appendForceAVX(cfg *plist.PlistDict) error {
	nv, err := child(cfg, "NVRAM")
	if err != nil {
		return err
	}
	add, err := child(nv, "Add")
	if err != nil {
		return err
	}
	a, err := child(add, apple)
	if err != nil {
		return err
	}
	var cur string
	if v, ok := a.Get("boot-args"); ok {
		if s, ok := v.(string); ok {
			cur = s
		}
	}
	args := strings.Fields(cur)
	if !slices.Contains(args, forceAVXArg) {
		args = append(args, forceAVXArg)
	}
	a.Set("boot-args", strings.Join(args, " "))
	return nil
}

func applyGenericPlatform(cfg *plist.PlistDict) (bool, error) {
	info, err := child(cfg, "PlatformInfo")
	if err != nil {
		return false, err
	}
	gen, err := child(info, "Generic")
	if err != nil {
		return false, err
	}
	prod, _ := gen.Get("SystemProductName")
	ser, _ := gen.Get("SystemSerialNumber")
	fresh := prod != genericProduct || ser == "" || ser == nil
	info.Set("Automatic", true)
	info.Set("UpdateDataHub", true)
	info.Set("UpdateNVRAM", true)
	info.Set("UpdateSMBIOS", true)
	info.Set("UpdateSMBIOSMode", "Create")
	gen.Set("SystemProductName", genericProduct)
	gen.Set("SpoofVendor", true)
	if fresh {
		gen.Set("SystemSerialNumber", randSerial(12))
		gen.Set("MLB", randSerial(17))
		gen.Set("SystemUUID", randUUID())
		rom := make([]byte, 6)
		_, _ = rand.Read(rom)
		gen.Set("ROM", rom)
	}
	return fresh, nil
}

func randSerial(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	out := make([]byte, n)
	for i, x := range b {
		out[i] = serialAlnum[int(x)%len(serialAlnum)]
	}
	return string(out)
}

func randUUID() string {
	var u [16]byte
	_, _ = rand.Read(u[:])
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08X-%04X-%04X-%04X-%012X", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

func cloneDict(d *plist.PlistDict) *plist.PlistDict {
	b, err := plist.WritePlist(d, false)
	if err != nil {
		return d
	}
	v, _, err := plist.ReadPlist(b)
	if err != nil {
		return d
	}
	if out, ok := v.(*plist.PlistDict); ok {
		return out
	}
	return d
}

func writeRootFile(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
