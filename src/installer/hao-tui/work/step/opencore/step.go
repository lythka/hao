package opencore

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// The step of the recipe hao-opencore (its apply.sh): the kernel repairs are bound to the Boot kernel collection the
// image has just linked and installed into the OpenCore configuration with IntelCommpage.kext, HaoExec is copied and
// stamped, and the finished configuration is checked. Three parts stay the kit's Python scripts, started as apply.sh
// starts them, each behind one function of Kit.

// Run starts a program and waits for it: one of macOS's tools by its name, or a program of the kit by its whole path,
// with STDIN as its standard input.
type Run func(ctx context.Context, stdin []byte, argv ...string) error

// Kit is the kit's Python and how it is started.
type Kit struct {
	Python string
	Run    Run
}

// StampIdentity writes the identity of the kernel collection COLLECTION into the executable of the HaoExec.kext at
// KEXT, in place, so that HaoExec stays inactive under any other kernel. SCRIPT is hao-runtime's stamp_identity.py.
func (k Kit) StampIdentity(ctx context.Context, script, collection, kext string) error {
	return k.Run(ctx, nil, k.Python, "-I", script, collection, kext)
}

// AMFIDyld adds to the configuration at CONFIG the one Kernel.Patch that keeps AMFI's dyld policy for hardened programs,
// bound to COLLECTION's AMFI and kernel version, and writes its record to RECORD. SCRIPT is the recipe's
// src/amfi_dyld.py and BINDER the staged kc-binder it reads the collection with.
func (k Kit) AMFIDyld(ctx context.Context, script, binder, collection, config, record string) error {
	return k.Run(ctx, nil, k.Python, "-I", script, "--binder", binder, "--boot-kc", collection, "--config", config, "--record", record)
}

const settingsOpen, settingsClose = `"$PY" - "$ESP/EFI/OC/config.plist" <<'PYCONFIG'` + "\n", "\nPYCONFIG\n"

// BootSettings changes the configuration at CONFIG in place: HaoExec's Kernel.Add entry, the OCLP kexts this image does
// not load, the boot arguments with AMFI's, and no OpenCore or Apple debug output. It is the program inside the
// recipe's apply.sh (APPLY), taken out whole and started as apply.sh starts it.
func (k Kit) BootSettings(ctx context.Context, apply []byte, config string) error {
	program, err := settingsProgram(apply)
	if err != nil {
		return err
	}
	return k.Run(ctx, program, k.Python, "-", config)
}

// settingsProgram is the program between the two marks of apply.sh, each of which must be there exactly once.
func settingsProgram(apply []byte) ([]byte, error) {
	text := string(apply)
	start, end := strings.Index(text, settingsOpen), strings.Index(text, settingsClose)
	if start < 0 || end < start || strings.Count(text, settingsOpen) != 1 || strings.Count(text, settingsClose) != 1 {
		return nil, errors.New("the recipe's apply.sh does not hold its boot settings where hao expects them")
	}
	return []byte(text[start+len(settingsOpen) : end+1]), nil
}

// Step is one run of the recipe's step.
type Step struct {
	// System and ESP are the mounted volumes, as entered folders and as the paths the kit's scripts get.
	System, ESP         *os.Root
	SystemPath, ESPPath string
	// RecipePath is the recipe's folder in the kit ($P). Its inputs may be links to where the kit keeps a row.
	RecipePath string
	// Output takes the records (PATCH_OUTPUT_DIR).
	Output string
	// Scratch is where the folder for the bound repairs is made and removed again; empty: /private/var/tmp.
	Scratch string
	// Target is the target's platform_data as JSON, or nil.
	Target []byte
	Kit    Kit
	Say    func(string)
	Now    func() time.Time
}

const (
	bootCollection = "System/Library/KernelCollections/BootKernelExtensions.kc"
	haoExec        = "EFI/OC/Kexts/HaoExec.kext"
	haoExecBinary  = "Contents/MacOS/HaoExec"
	// internalInstall is the edit of golden-gate-dyld-internal: dyld's internalInstall() answers true.
	internalInstall = "554889e5bf1000000031c00f1f0085c00f94c05dc3"
)

// replaceFile puts CONTENT at NAME of ROOT through a new file beside it, so a stop leaves the old file or the new one.
func replaceFile(root *os.Root, name string, content []byte) error {
	tmp := name + ".new"
	if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// copyData copies SRC of FROM onto DST of TO as ditto --norsrc --noextattr --noacl does: content and modification
// times only, into what is there; the EFI partition keeps nothing else.
func copyData(from *os.Root, src string, to *os.Root, dst string) error {
	return fs.WalkDir(from.FS(), src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := path.Join(dst, strings.TrimPrefix(strings.TrimPrefix(p, src), "/"))
		st, err := from.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case st.IsDir():
			return to.MkdirAll(target, 0o755)
		case st.Mode().IsRegular():
			content, err := from.ReadFile(p)
			if err != nil {
				return err
			}
			if err := to.WriteFile(target, content, 0o644); err != nil {
				return err
			}
			return to.Chtimes(target, st.ModTime(), st.ModTime())
		}
		return fmt.Errorf("%s is neither a file nor a folder: it cannot be on the EFI partition", p)
	})
}

// installRepairs is CONFIG with the artifact's recorded kernel repairs and its IntelCommpage entry; everything else of
// the target's configuration stays (src/repairs.py). COLLECTION must be the one the artifact was bound to: the repairs
// hold addresses of its layout.
func installRepairs(config []byte, artifact *os.Root, collection []byte) ([]byte, int, error) {
	record, _, err := readObject(artifact, "build.json")
	if err != nil {
		return nil, 0, err
	}
	capture := record.Obj("inputs").Obj("early_vm_repair").Obj("capture")
	if capture == nil || sha(collection) != capture.Str("collection_sha256") {
		return nil, 0, errors.New("Target BootKC differs from the recorded kernel collection")
	}
	donorBytes, err := artifact.ReadFile(configPath)
	if err != nil {
		return nil, 0, err
	}
	patches, err := recordedPatches(record, donorBytes)
	if err != nil {
		return nil, 0, err
	}
	donor, _, err := patch.ReadPlist(donorBytes)
	if err != nil {
		return nil, 0, err
	}
	root, _, err := patch.ReadPlist(config)
	if err != nil {
		return nil, 0, fmt.Errorf("the OpenCore configuration is no property list: %w", err)
	}
	kernel, _ := plistGet(root, "Kernel").(*patch.PlistDict)
	existing, add := plistList(plistGet(kernel, "Patch")), plistList(plistGet(kernel, "Add"))
	if existing == nil || add == nil {
		return nil, 0, errors.New("the OpenCore configuration has no Kernel.Patch or Kernel.Add")
	}
	comments := map[string]bool{}
	for _, p := range patches {
		comments[plistGet(p, "Comment").(string)] = true
	}
	kept := &patch.PlistArray{}
	for _, p := range existing.Items {
		comment, ok := plistGet(p, "Comment").(string)
		if !ok {
			return nil, 0, errors.New("a Kernel.Patch entry of the OpenCore configuration has no Comment")
		}
		if !comments[comment] && !strings.HasPrefix(comment, "Startup trace ") {
			kept.Items = append(kept.Items, p)
		}
	}
	for _, p := range patches {
		kept.Items = append(kept.Items, p)
	}
	kernel.Set("Patch", kept)
	const bundle = "IntelCommpage.kext"
	var entries []any
	for _, e := range plistList(plistGet(plistGet(donor, "Kernel"), "Add")).Items {
		if plistGet(e, "BundlePath") == bundle {
			entries = append(entries, e)
		}
	}
	if len(entries) != 1 {
		return nil, 0, errors.New("the repair artifact has no single IntelCommpage Kernel.Add entry")
	}
	others := &patch.PlistArray{}
	for _, e := range add.Items {
		name, ok := plistGet(e, "BundlePath").(string)
		if !ok {
			return nil, 0, errors.New("a Kernel.Add entry of the OpenCore configuration has no BundlePath")
		}
		if name != bundle {
			others.Items = append(others.Items, e)
		}
	}
	others.Items = append(others.Items, entries[0])
	kernel.Set("Add", others)
	out, err := patch.WritePlist(sortedPlist(root), false)
	return out, len(patches), err
}

func (s Step) say(text string) {
	if s.Say != nil {
		s.Say(text)
	}
}

// Apply runs the step. Every check of the binding is made before the EFI partition is written to: a collection that is
// refused leaves it as it was. After that the kext files are copied and the configuration is replaced whole at each
// change, so a stop leaves a configuration that is complete but may lack the later changes; the step can be run again.
func (s Step) Apply(ctx context.Context) error {
	if s.Now == nil {
		s.Now = time.Now
	}
	scratch := s.Scratch
	if scratch == "" {
		scratch = "/private/var/tmp"
	}
	if resolved, err := filepath.EvalSymlinks(scratch); err == nil {
		scratch = resolved
	}
	work, err := os.MkdirTemp(scratch, "kernel-repairs.")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	collection, err := s.System.ReadFile(bootCollection)
	if err != nil {
		return err
	}
	collectionPath := filepath.Join(s.SystemPath, bootCollection)
	recipe, err := os.OpenRoot(s.RecipePath)
	if err != nil {
		return err
	}
	defer recipe.Close()
	// an input is a folder or file of the kit, or a link to one: it is entered where it really is
	input := func(name string) (string, error) {
		return filepath.EvalSymlinks(filepath.Join(s.RecipePath, "inputs", name))
	}
	rowPath, err := input("kernel_repair_efi")
	if err != nil {
		return err
	}
	row, err := os.OpenRoot(rowPath)
	if err != nil {
		return err
	}
	defer row.Close()
	profilePath, err := input("kernel_repair_binding")
	if err != nil {
		return err
	}
	profile, err := os.ReadFile(filepath.Join(profilePath, "profile.json"))
	if err != nil {
		return err
	}
	headerPath, err := input("intel_commpage_abi")
	if err != nil {
		return err
	}
	header, err := os.ReadFile(headerPath)
	if err != nil {
		return err
	}
	runtimePath, err := input("hao_runtime")
	if err != nil {
		return err
	}
	runtime, err := os.OpenRoot(runtimePath)
	if err != nil {
		return err
	}
	defer runtime.Close()
	stage, err := recipe.OpenRoot("build")
	if err != nil {
		return err
	}
	defer stage.Close()
	if err := context.Cause(ctx); err != nil {
		return err
	}

	// kmutil writes its build folder and a new UUID into every collection. The recorded repairs bind unchanged only
	// after every member they use was found identical.
	rowBound := filepath.Join(work, "artifact")
	record, err := Recorded{Recipe: recipe, Profile: profile, Artifact: row,
		ArtifactPath: rowPath, Collection: collection,
		CollectionPath: collectionPath, Output: rowBound, Now: s.Now}.Bind()
	if err != nil {
		s.say("hao-opencore: " + err.Error())
		s.say("hao-opencore: the recorded repairs do not bind to this BootKC; kc-binder binds it on its own")
		rowBound = ""
	} else if err := os.WriteFile(filepath.Join(s.Output, "kernel-repair-binding.json"), record, 0o644); err != nil {
		return err
	}
	// The binder computes the repairs from this collection. It refuses unless they equal the recorded repairs bound
	// above or, when those were refused, unless IntelCommpage's compiled facts hold for this collection.
	boundPath := filepath.Join(work, "bound")
	record, mode, err := Binding{Stage: stage, Collection: collection, Row: row, Profile: profile, Header: header,
		RowBound: rowBound, Out: boundPath, Now: s.Now}.Bind()
	if err != nil {
		return fmt.Errorf("kc_bind: %w", err)
	}
	if err := os.WriteFile(filepath.Join(s.Output, "kc-binder.json"), record, 0o644); err != nil {
		return err
	}
	s.say(fmt.Sprintf("kc_bind: %s (%s)", mode, boundPath))
	bound, err := os.OpenRoot(boundPath)
	if err != nil {
		return err
	}
	defer bound.Close()
	config, err := s.ESP.ReadFile(Config)
	if err != nil {
		return err
	}
	repaired, count, err := installRepairs(config, bound, collection)
	if err != nil {
		return err
	}
	dyld, err := s.System.ReadFile("usr/lib/dyld")
	if err != nil {
		return err
	}
	pattern, _ := hex.DecodeString(internalInstall)
	if !bytes.Contains(dyld, pattern) {
		// Without that dyld, an image without the ic_csr_internal boot argument would run 27's Metal in place of OCLP's.
		return fmt.Errorf("hao-opencore: %s lacks the internalInstall edit (golden-gate-dyld-internal missing from the set): OCLP's Metal roots would not load without ic_csr_internal",
			filepath.Join(s.SystemPath, "usr/lib/dyld"))
	}
	apply, err := recipe.ReadFile("apply.sh")
	if err != nil {
		return err
	}
	if _, err := settingsProgram(apply); err != nil {
		return err
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}

	// From here the EFI partition changes. It keeps data only.
	if err := copyData(bound, commpageKext, s.ESP, commpageKext); err != nil {
		return err
	}
	// HaoExec.kext's other files come from the overlays; its executable is the row's, stamped for this collection.
	if err := s.ESP.MkdirAll(path.Join(haoExec, "Contents/MacOS"), 0o755); err != nil {
		return err
	}
	if err := copyData(runtime, path.Join("HaoExec.kext", haoExecBinary), s.ESP, path.Join(haoExec, haoExecBinary)); err != nil {
		return err
	}
	if err := s.Kit.StampIdentity(ctx, filepath.Join(s.RecipePath, "inputs/hao_runtime/stamp_identity.py"), collectionPath,
		filepath.Join(s.ESPPath, haoExec)); err != nil {
		return err
	}
	if err := replaceFile(s.ESP, Config, repaired); err != nil {
		return err
	}
	s.say(fmt.Sprintf("Installed %d recorded kernel repairs and IntelCommpage.kext; retained target OCLP settings", count))
	configFile := filepath.Join(s.ESPPath, Config)
	if err := s.Kit.AMFIDyld(ctx, filepath.Join(s.RecipePath, "src/amfi_dyld.py"), filepath.Join(s.RecipePath, "build"),
		collectionPath, configFile, filepath.Join(s.Output, "amfi-dyld.json")); err != nil {
		return err
	}
	if err := s.Kit.BootSettings(ctx, apply, configFile); err != nil {
		return err
	}
	if err := s.Kit.Run(ctx, nil, "plutil", "-lint", configFile); err != nil {
		return err
	}
	// Every enabled kext, kernel patch, quirk, security value and NVRAM key of the finished configuration has a recorded
	// reason, and every enabled third-party kext is its pinned upstream release.
	reasons, err := recipe.OpenRoot("src")
	if err != nil {
		return err
	}
	defer reasons.Close()
	return Audit(ctx, s.ESP, reasons, s.Target)
}
