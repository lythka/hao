package write

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

const (
	scanPolicy    = 0x00000801 // FILE_SYSTEM_LOCK and FS_NTFS (Basic Data partitions), no DEVICE_LOCK
	logTarget     = 0x41       // OpenCore's log on, to a file: slow through a Mac's firmware, so only when asked for
	pickerTimeout = 5          // seconds OpenCore's picker shows the Recovery, its only entry, before it starts it
	recoveryLabel = "hao Installer"

	nvBoot  = "7C436110-AB2A-4BBB-A880-FE41995C9F82"
	nvPatch = "4D1FDA02-38C7-4A6A-9CC6-4BCCA8B30102"
	nvIAS   = "4D1EDE05-38C7-4A6A-9CC6-4BCCA8B38C14"

	configPath    = "EFI/OC/config.plist"
	bootstrapPath = "System/Library/CoreServices/boot.efi"
	removablePath = "EFI/BOOT/BOOTX64.EFI"
	kextsDir      = "EFI/OC/Kexts"
	volumeIcon    = ".VolumeIcon.icns"
)

// esp is the EFI partition's content in memory (about 35 MB), so each file is written once, finished. FAT does not tell
// names apart by case, so a name is looked up without it.
type esp struct {
	files map[string]*espFile // by name in lower case
	dirs  []string
}

type espFile struct {
	name string
	data []byte
}

func (e *esp) get(name string) *espFile { return e.files[strings.ToLower(name)] }

func (e *esp) set(name string, data []byte) {
	if f := e.get(name); f != nil {
		f.data = data // the name stays as it was, as on FAT
		return
	}
	e.files[strings.ToLower(name)] = &espFile{name, data}
}

func (e *esp) sorted() []*espFile {
	out := make([]*espFile, 0, len(e.files))
	for _, f := range e.files {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b *espFile) int { return strings.Compare(a.name, b.name) })
	return out
}

// readESP reads the target's OpenCore files: the ESP row's tar, or the folder the kit's install writes (ASSEMBLY-SOURCE/esp).
// Only folders and regular files are taken, and no path that leaves the folder. It returns their sha256 for the record.
func readESP(ctx context.Context, from string) (*esp, string, error) {
	e := &esp{files: map[string]*espFile{}}
	info, err := os.Stat(from)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() {
		root, err := os.OpenRoot(from)
		if err != nil {
			return nil, "", err
		}
		defer root.Close()
		sum, err := contentSHA256(ctx, root, ".", nil, func(name string) (string, error) {
			f, err := plain(root, name)
			if err != nil {
				return "", err
			}
			defer f.Close()
			data, err := io.ReadAll(f)
			e.set(name, data)
			return work.SHA256(data), err
		})
		if err != nil {
			return nil, "", err
		}
		all, err := list(ctx, root, ".", nil)
		for _, x := range all {
			if x.info.IsDir() {
				e.dirs = append(e.dirs, x.name)
			}
		}
		return e, sum, err
	}
	raw, err := os.ReadFile(from)
	if err != nil {
		return nil, "", err
	}
	for t := tar.NewReader(bytes.NewReader(raw)); ; {
		h, err := t.Next()
		if err == io.EOF {
			return e, work.SHA256(raw), nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", from, err)
		}
		name := path.Clean(h.Name)
		if name == "." || !filepath.IsLocal(name) || slices.Contains(strings.Split(h.Name, "/"), "..") {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			e.dirs = append(e.dirs, name)
		case tar.TypeReg:
			data, err := io.ReadAll(t)
			if err != nil {
				return nil, "", fmt.Errorf("%s: %w", from, err)
			}
			e.set(name, data)
		}
	}
}

// Kexts are the kernel extensions OpenCore adds to the Recovery: an overlay folder (pipeline/materialize.py) and the order
// to add them in (the recipes' kexts.txt: what others depend on comes first).
type Kexts struct {
	Overlay string
	Order   []string // bundle identifiers
}

type kext struct{ id, bundle, executable string }

// recoveryKexts finds the kexts of K's order in its overlay. FILES is everything below the overlay's Kexts folder.
func recoveryKexts(k Kexts, files map[string][]byte) ([]kext, error) {
	found := map[string]kext{}
	for name, data := range files {
		bundle, ok := strings.CutSuffix(name, "/Contents/Info.plist")
		if !ok || path.Ext(bundle) != ".kext" {
			continue
		}
		var info struct{ CFBundleIdentifier, CFBundleExecutable string }
		if _, err := plist.Unmarshal(data, &info); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		x := kext{id: info.CFBundleIdentifier, bundle: bundle}
		if exe := info.CFBundleExecutable; exe != "" && files[bundle+"/Contents/MacOS/"+exe] != nil {
			x.executable = "Contents/MacOS/" + exe
		}
		found[x.id] = x
	}
	out := make([]kext, 0, len(k.Order))
	var missing []string
	for _, id := range k.Order {
		if x, ok := found[id]; ok {
			out = append(out, x)
		} else {
			missing = append(missing, id)
		}
	}
	if missing != nil {
		return nil, fmt.Errorf("the Recovery kexts %s are not in %s", strings.Join(missing, ", "), k.Overlay)
	}
	return out, nil
}

// addKexts puts K's files into E and its kexts into the config's Kernel Add: enabled, x86_64, any kernel.
func addKexts(ctx context.Context, c map[string]any, e *esp, k Kexts) error {
	root, err := os.OpenRoot(filepath.Join(k.Overlay, "files", filepath.FromSlash(kextsDir)))
	if errors.Is(err, fs.ErrNotExist) {
		_, err = recoveryKexts(k, nil)
		return err
	}
	if err != nil {
		return err
	}
	defer root.Close()
	all, err := list(ctx, root, ".", nil)
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	for _, x := range all {
		if x.info.Mode().IsRegular() {
			if files[x.name], err = root.ReadFile(x.name); err != nil {
				return err
			}
		}
	}
	kexts, err := recoveryKexts(k, files)
	if err != nil {
		return err
	}
	for name, data := range files {
		e.set(path.Join(kextsDir, name), data)
	}
	kernel, err := dict(c, "Kernel")
	if err != nil {
		return err
	}
	add, err := dicts(kernel, "Add")
	if err != nil {
		return err
	}
	for _, x := range kexts {
		if slices.ContainsFunc(add, func(have map[string]any) bool { return have["BundlePath"] == x.bundle }) {
			return fmt.Errorf("OpenCore already adds %s", x.bundle)
		}
		kernel["Add"] = append(kernel["Add"].([]any), map[string]any{"Arch": "x86_64", "BundlePath": x.bundle,
			"Comment": "hao Recovery: " + x.id, "Enabled": true, "ExecutablePath": x.executable, "MaxKernel": "",
			"MinKernel": "", "PlistPath": "Contents/Info.plist"})
	}
	return nil
}

// dict is the dictionary at PATH of C.
func dict(c map[string]any, path ...string) (map[string]any, error) {
	for i, k := range path {
		d, ok := c[k].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("OpenCore's config has no %s", strings.Join(path[:i+1], "/"))
		}
		c = d
	}
	return c, nil
}

// orNew is C's dictionary K, made when it is not there.
func orNew(c map[string]any, k string) map[string]any {
	d, ok := c[k].(map[string]any)
	if !ok {
		d = map[string]any{}
		c[k] = d
	}
	return d
}

// dicts is C's list K of dictionaries; a missing one is empty.
func dicts(c map[string]any, k string) ([]map[string]any, error) {
	all, ok := c[k].([]any)
	if !ok && c[k] != nil {
		return nil, fmt.Errorf("OpenCore's config: %s is not a list", k)
	}
	out := make([]map[string]any, len(all))
	for i, x := range all {
		if out[i], ok = x.(map[string]any); !ok {
			return nil, fmt.Errorf("OpenCore's config: %s has an entry of another form", k)
		}
	}
	return out, nil
}

// openCoreConfig changes the target's OpenCore config C so that it starts the installer's Recovery, an unsigned
// BaseSystem.dmg, the way the NetBoot Recovery is started.
func openCoreConfig(c map[string]any) error {
	var errs []error
	at := func(path ...string) map[string]any {
		d, err := dict(c, path...)
		errs = append(errs, err)
		return d
	}
	misc, sec, boot, quirks := at("Misc"), at("Misc", "Security"), at("Misc", "Boot"), at("UEFI", "Quirks")
	kernel, nvram, nvAdd, vars := at("Kernel"), at("NVRAM"), at("NVRAM", "Add"), at("NVRAM", "Add", nvBoot)
	if err := errors.Join(errs...); err != nil {
		return err
	}
	add, err := dicts(kernel, "Add")
	if err != nil {
		return err
	}
	patches, ok := kernel["Patch"].([]any)
	if !ok {
		return errors.New("OpenCore's config has no Kernel/Patch")
	}
	bootArgs, ok := vars["boot-args"].(string)
	if !ok {
		return errors.New("OpenCore's config has no boot-args")
	}
	sec["DmgLoading"], sec["ScanPolicy"] = "Any", scanPolicy
	misc["BlessOverride"] = []any{`\com.apple.recovery.boot\`}
	boot["LauncherOption"], boot["HideAuxiliary"] = "Disabled", false
	quirks["RequestBootVarRouting"] = false
	generic := false // VMs and PCs: their config has VirtualSMC, which a Mac's never has
	for _, k := range add {
		switch k["BundlePath"] {
		case "AutoPkgInstaller.kext":
			k["Enabled"] = false
		case "VirtualSMC.kext":
			generic = generic || k["Enabled"] == true
		}
	}
	args := strings.Fields(bootArgs)
	want := []string{"amfi=0x80"}
	if generic { // without it the Recovery never draws under QEMU with OCLP's Lilu and VirtualSMC
		want = append(want, "-lilubetaall")
	}
	for _, a := range want {
		if !slices.Contains(args, a) {
			args = append(args, a)
		}
	}
	vars["boot-args"] = strings.Join(args, " ")
	if generic {
		identity(orNew(orNew(c, "PlatformInfo"), "Generic"))
	}
	if rev, ok := nvAdd[nvPatch].(map[string]any); ok {
		if v, ok := rev["revpatch"].(string); ok {
			rev["revpatch"] = strings.Join(slices.DeleteFunc(strings.Split(v, ","), func(s string) bool { return s == "sbvmm" }), ",")
		}
	}
	ias, _ := nvAdd[nvIAS].(map[string]any)
	for _, k := range []string{"IASInstallPhaseList", "IASCurrentInstallPhase", "DefaultBackgroundColor"} {
		delete(ias, k)
	}
	if del, ok := nvram["Delete"].(map[string]any); ok {
		if names, ok := del[nvIAS].([]any); ok {
			del[nvIAS] = slices.DeleteFunc(names, func(n any) bool { return n == "IASInstallPhaseList" || n == "IASCurrentInstallPhase" })
		}
	}
	kernel["Patch"] = append(patches, map[string]any{
		"Arch": "x86_64", "Base": "", "Comment": "netrec: even boot progress bar (vc_progressmeter_task incr[])",
		"Count": 1, "Enabled": true, "Identifier": "kernel", "Limit": 0, "Mask": []byte{}, "ReplaceMask": []byte{},
		"MinKernel": "25.0.0", "MaxKernel": "25.99.99", "Skip": 0,
		"Find":    []byte("\x10\x27\x10\x27\x00\x20\x00\x10\x00\x08\x80\x01\x80\x01\x40\x00"),
		"Replace": bytes.Repeat([]byte{0xff}, 16)})
	return nil
}

const (
	serialAlphabet = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	serialYears    = "CDFGHJKLMNPQRSTVWXYZ"        // the 4th character of a 12-character serial number
	serialWeeks    = "123456789CDFGHJKLMNPQRTVWXY" // the 5th
)

// identity fills a blank machine identity with random values, new for each installer and never a real Mac's. The serial
// number has Apple's 12-character form: macOS reads the year and week from it, and one without them stalled the
// Recovery's CPU power management under QEMU.
func identity(g map[string]any) {
	if text(g["SystemSerialNumber"]) != "" && text(g["SystemUUID"]) != "" {
		return
	}
	pick := func(n int, alphabet string) string {
		out := make([]byte, n)
		for i := range out {
			x, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet)))) // crypto/rand does not fail
			out[i] = alphabet[x.Int64()]
		}
		return string(out)
	}
	u, rom := make([]byte, 16), make([]byte, 6)
	_, _ = rand.Read(u)
	_, _ = rand.Read(rom)
	u[6], u[8] = u[6]&0x0f|0x40, u[8]&0x3f|0x80 // a version 4 UUID
	g["SystemSerialNumber"] = pick(3, serialAlphabet) + pick(1, serialYears) + pick(1, serialWeeks) + pick(7, serialAlphabet)
	g["MLB"], g["ROM"] = pick(17, serialAlphabet), rom
	g["SystemUUID"] = fmt.Sprintf("%X-%X-%X-%X-%X", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}

func text(v any) string { s, _ := v.(string); return s }

// startupFiles are the driver that draws the installer's first screen and the drive's icon, from installer-boot.tar.
func startupFiles(file string) (loading, icon []byte, err error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	got := map[string][]byte{}
	for t := tar.NewReader(bytes.NewReader(raw)); ; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if h.Name != "HaoLoading.efi" && h.Name != "hao.icns" {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size > 1<<20 {
			return nil, nil, errors.New("the installer startup files are damaged")
		}
		if got[h.Name], err = io.ReadAll(t); err != nil {
			return nil, nil, err
		}
	}
	if got["HaoLoading.efi"] == nil || got["hao.icns"] == nil {
		return nil, nil, errors.New("the installer startup files are damaged")
	}
	return got["HaoLoading.efi"], got["hao.icns"], nil
}

// openCoreFiles is the EFI partition's content for B, with the config that was written into it. OpenCore stays as OCLP
// installs it: its Bootstrap is what a Mac's firmware starts, and it loads EFI/OC/OpenCore.efi. Starting OpenCore.efi
// itself from a Basic Data partition hung the boot picker of two MacBook Pros.
func openCoreFiles(ctx context.Context, b Boot) (e *esp, c map[string]any, sum string, err error) {
	if e, sum, err = readESP(ctx, b.OpenCore); err != nil {
		return nil, nil, "", err
	}
	for _, need := range []string{"EFI/OC/OpenCore.efi", configPath} {
		if e.get(need) == nil {
			return nil, nil, "", fmt.Errorf("%s has no %s", b.OpenCore, need)
		}
	}
	if f := e.get(bootstrapPath); f != nil { // a Mac's layout: the Bootstrap is also what a removable drive starts
		e.set(removablePath, f.data)
	} else if e.get(removablePath) == nil { // the layout for VMs and PCs has only that one
		return nil, nil, "", fmt.Errorf("the OpenCore files %s have no Bootstrap (%s or %s)", b.OpenCore, bootstrapPath, removablePath)
	}
	if _, err = plist.Unmarshal(e.get(configPath).data, &c); err != nil {
		return nil, nil, "", fmt.Errorf("OpenCore's config: %w", err)
	}
	if err = openCoreConfig(c); err != nil {
		return nil, nil, "", err
	}
	misc, uefi := c["Misc"].(map[string]any), c["UEFI"].(map[string]any) // openCoreConfig needed both
	boot := misc["Boot"].(map[string]any)
	// Without the picker the Mac's own boot picker stays on screen, frozen, while OpenCore reads the Recovery.
	boot["ShowPicker"], boot["Timeout"] = true, pickerTimeout
	if b.Startup != "" { // hao's driver draws instead; Escape or 0 still opens the picker
		loading, icon, err := startupFiles(b.Startup)
		if err != nil {
			return nil, nil, "", err
		}
		boot["ShowPicker"], boot["Timeout"], boot["PickerMode"] = false, 0, "Builtin"
		orNew(uefi, "Output")["InitialMode"] = "Text"
		drivers, err := dicts(uefi, "Drivers")
		if err != nil {
			return nil, nil, "", err
		}
		now := []any{map[string]any{"Path": "HaoLoading.efi", "Enabled": true, "Arguments": "",
			"Comment": "hao installer startup message", "LoadEarly": false}}
		for _, d := range drivers {
			if d["Path"] != "HaoLoading.efi" {
				now = append(now, d)
			}
		}
		uefi["Drivers"] = now
		e.set("EFI/OC/Drivers/HaoLoading.efi", loading)
		e.set(volumeIcon, icon)
	}
	tools, err := dicts(misc, "Tools")
	if err != nil {
		return nil, nil, "", err
	}
	for _, t := range tools { // the Recovery is the only entry; HideAuxiliary would hide it too
		t["Enabled"] = false
	}
	drivers, err := dicts(uefi, "Drivers")
	if err != nil {
		return nil, nil, "", err
	}
	for _, d := range drivers {
		if strings.HasSuffix(text(d["Path"]), "ResetNvramEntry.efi") {
			d["Enabled"] = false
		}
	}
	orNew(misc, "Debug")["Target"] = 0
	if b.Log {
		orNew(misc, "Debug")["Target"] = logTarget
	}
	if b.Kexts != nil {
		if err := addKexts(ctx, c, e, *b.Kexts); err != nil {
			return nil, nil, "", err
		}
	}
	data, err := patch.WritePlist(c, false)
	if err != nil {
		return nil, nil, "", err
	}
	e.set(configPath, data)
	return e, c, sum, nil
}
