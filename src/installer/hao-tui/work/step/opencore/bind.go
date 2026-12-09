package opencore

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// Binding binds the kernel repairs to the Boot kernel collection an image has just linked and checks them against the
// row (src/kc_bind.py). What it writes is the artifact the repairs are installed from: build.json, EFI/OC/config.plist,
// IntelCommpage.kext, capture.json and commpage-table.json.
//
//   - binder: the binder computed the repairs, and they equal the row's bound artifact byte for byte, the profile's patch
//     sites and IntelCommpage's bindings. The table written for this collection is the one the kext holds.
//   - binder-only: the recorded repairs did not bind, and the binder bound the collection. A kext with the table gets this
//     collection's table; its lines that are facts of code must still hold. A kext from before the table must have every
//     collection-dependent line equal.
//   - row: no binder recipe names this kernel; the row's bound artifact is used as it is.
type Binding struct {
	// Stage is the binder's recipes and pinned files as the recipe's make.sh staged them, with stage.json.
	Stage *os.Root
	// Collection is the Boot kernel collection; CollectionSHA is its sha256 if already computed.
	Collection    []byte
	CollectionSHA string
	// Row is the repair artifact (kernel_repair_efi); Profile the binding profile; Header the commpage_abi.hpp the kext
	// was compiled with.
	Row     *os.Root
	Profile []byte
	Header  []byte
	// RowBound is what Recorded.Bind wrote; empty when the recorded repairs did not bind.
	RowBound string
	// Out is a folder that does not exist yet; it exists afterwards only when every check passed.
	Out string
	Now func() time.Time
}

const commpageBinary = "Contents/MacOS/IntelCommpage"
const binderRecipes = "src/kernel/kc-binder/recipes"

func kextFiles(root *os.Root) (map[string]string, error) {
	_, digests, err := filesBelow(root, commpageKext)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	return digests, err
}

// copyTree copies the folder SRC of FROM to DST of TO: folders and the content of files, with their modes.
func copyTree(from *os.Root, src string, to *os.Root, dst string) error {
	return fs.WalkDir(from.FS(), src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := path.Join(dst, strings.TrimPrefix(strings.TrimPrefix(p, src), "/"))
		st, err := from.Stat(p)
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
			return to.WriteFile(target, content, st.Mode().Perm())
		}
		return fmt.Errorf("%s is neither a file nor a folder", p)
	})
}

// plistSame says that two values of a property list are equal with the same type.
func plistSame(a, b any) bool {
	if x, ok := a.([]byte); ok {
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	}
	return reflect.TypeOf(a) == reflect.TypeOf(b) && a == b
}

func describe(v any) string {
	if b, ok := v.([]byte); ok {
		return fmt.Sprintf("%d bytes sha256 %s", len(b), work.SHA256(b)[:16])
	}
	return fmt.Sprintf("%#v", v)
}

var patchFields = []string{"Arch", "Base", "Comment", "Count", "Enabled", "Find", "Identifier", "Limit", "Mask",
	"MaxKernel", "MinKernel", "Replace", "ReplaceMask", "Skip"}

// repairDifferences compares what the binder computed with a bound repair artifact: every field of every patch, the
// configuration's bytes and the capture. Nothing is tolerated.
func repairDifferences(patches []kernelPatch, config []byte, capture *pyjson.Object, kc *collection, artifact *os.Root) ([]string, error) {
	var bad []string
	recordedBytes, err := artifact.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	root, _, err := patch.ReadPlist(recordedBytes)
	if err != nil {
		return nil, err
	}
	recorded := plistList(plistGet(plistGet(root, "Kernel"), "Patch"))
	if recorded == nil {
		return nil, errors.New("the bound artifact's configuration has no Kernel.Patch")
	}
	if len(recorded.Items) != len(patches) {
		bad = append(bad, fmt.Sprintf("Kernel.Patch count: %d computed, %d recorded", len(patches), len(recorded.Items)))
	}
	for i := 0; i < len(patches) && i < len(recorded.Items); i++ {
		entry, ok := recorded.Items[i].(*patch.PlistDict)
		if !ok {
			return nil, errors.New("a recorded Kernel.Patch entry is no dictionary")
		}
		computed := patches[i].plist()
		name, ok := plistGet(entry, "Comment").(string)
		if !ok {
			name = "?"
		}
		keys := slices.Sorted(slices.Values(append(slices.Clone(entry.Keys), computed.Keys...)))
		for _, key := range slices.Compact(keys) {
			a, b := plistGet(computed, key), plistGet(entry, key)
			if !plistSame(a, b) {
				bad = append(bad, fmt.Sprintf("%s: %s: computed %s, recorded %s", name, key, describe(a), describe(b)))
			}
		}
		if slices.ContainsFunc(entry.Keys, func(k string) bool { return !slices.Contains(patchFields, k) }) {
			bad = append(bad, name+": keys: recorded entry has keys the binder does not know")
		}
	}
	if !bytes.Equal(config, recordedBytes) {
		bad = append(bad, fmt.Sprintf("config.plist bytes: %d bytes sha256 %s", len(recordedBytes), work.SHA256(recordedBytes)[:16]))
	}
	build, _, err := readObject(artifact, "build.json")
	if errors.Is(err, fs.ErrNotExist) {
		return bad, nil
	}
	if err != nil {
		return nil, err
	}
	recordedCapture := build.Obj("inputs").Obj("early_vm_repair").Obj("capture")
	if recordedCapture == nil {
		return nil, errors.New("the bound artifact's record has no capture")
	}
	own := recordedCapture.Str("collection_sha256") == kc.sha256
	keys := slices.Sorted(slices.Values(append(capture.Keys(), recordedCapture.Keys()...)))
	for _, key := range slices.Compact(keys) {
		a, b := capture.Get(key), recordedCapture.Get(key)
		if key == "collection_sha256" && !own {
			if a != kc.sha256 {
				bad = append(bad, "capture: collection_sha256: this collection (the recorded capture names the bootstrap collection)")
			}
			continue
		}
		if !pyjson.Equal(a, b) || capture.Has(key) != recordedCapture.Has(key) {
			bad = append(bad, fmt.Sprintf("capture: %s: computed %s, recorded %s", key, pyjson.Dumps(a, -1, false), pyjson.Dumps(b, -1, false)))
		}
	}
	return bad, nil
}

// bindingDifferences compares the computed patch sites and IntelCommpage's addresses with a binding profile.
func bindingDifferences(patches []kernelPatch, table *pyjson.Object, kc *collection, profile *pyjson.Object) ([]string, error) {
	var bad []string
	sites := profile.List("patches")
	for i := 0; i < len(patches) && i < len(sites); i++ {
		p := patches[i]
		computed := patchSite{p.comment, "kernel", bytes.Index(kc.data, p.find), len(p.find), p.find, p.replace}.json()
		if !pyjson.Equal(computed, sites[i]) {
			recorded, _ := sites[i].(*pyjson.Object)
			bad = append(bad, fmt.Sprintf("binding patch site: %s: computed %s, recorded %s", recorded.Str("comment"),
				pyjson.Dumps(computed, -1, false), pyjson.Dumps(sites[i], -1, false)))
		}
	}
	if len(patches) != len(sites) {
		bad = append(bad, fmt.Sprintf("binding patch site count: %d / %d", len(patches), len(sites)))
	}
	recorded := map[uint64]tableAddress{}
	for _, item := range profile.List("abi_bindings") {
		b, _ := item.(*pyjson.Object)
		address, err := parseAddress(b.Get("address"))
		offset, ok := b.Int("offset")
		if err != nil || !ok || offset < 0 {
			return nil, errors.New("the binding profile's abi_bindings cannot be read")
		}
		recorded[address] = tableAddress{b.Str("member"), b.Str("segment"), uint64(offset)}
	}
	mine, err := tableAddresses(table, kc)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(slices.Sorted(maps.Keys(mine)), slices.Sorted(maps.Keys(recorded))) {
		bad = append(bad, fmt.Sprintf("abi_bindings addresses: %d computed, %d recorded", len(mine), len(recorded)))
	}
	for _, address := range slices.Sorted(maps.Keys(mine)) {
		if r, ok := recorded[address]; ok && r != mine[address] {
			bad = append(bad, fmt.Sprintf("abi_binding %#x: computed %v, recorded %v", address, mine[address], r))
		}
	}
	return bad, nil
}

// headerDifferences compares every collection-dependent definition of commpage_abi.hpp, line for line; ONLY, when
// given, limits it to those names.
func headerDifferences(lines []abiLine, header string, only []string) []string {
	recorded := headerDefinitions(header)
	var bad []string
	for _, l := range lines {
		if only != nil && !slices.Contains(only, l.name) {
			continue
		}
		if have, ok := recorded[l.name]; !ok || have != l.line {
			bad = append(bad, fmt.Sprintf("commpage_abi.hpp %s: computed %q, recorded %q", l.name, l.line, have))
		}
	}
	return bad
}

// Bind does the binding and returns its record and mode. An error is a refusal; Out does not exist then.
func (b Binding) Bind() (record []byte, mode string, err error) {
	v, err := pyjson.Decode(b.Profile)
	profile, _ := v.(*pyjson.Object)
	if err != nil || profile == nil {
		return nil, "", errors.New("the binding profile is no JSON object")
	}
	if work.SHA256(b.Header) != profile.Str("abi_header_sha256") {
		return nil, "", errors.New("the commpage_abi.hpp given is not the one the binding profile (and IntelCommpage.kext) pins")
	}
	rowKext, err := kextFiles(b.Row)
	if err != nil {
		return nil, "", err
	}
	expected := map[string]string{}
	listed := profile.Obj("payload_files")
	for _, k := range listed.Keys() {
		if strings.HasPrefix(k, commpageKext+"/") {
			expected[k] = listed.Str(k)
		}
	}
	if len(expected) == 0 || !maps.Equal(rowKext, expected) {
		return nil, "", errors.New("IntelCommpage.kext in the row differs from the files the binding profile lists")
	}
	staged, _, err := readObject(b.Stage, "stage.json")
	if err != nil {
		return nil, "", err
	}
	stagedFiles := staged.Obj("files")
	if stagedFiles == nil {
		return nil, "", errors.New("the staged kc-binder has no list of its files")
	}
	for _, relative := range slices.Sorted(slices.Values(stagedFiles.Keys())) {
		content, err := b.Stage.ReadFile(relative)
		if err != nil {
			return nil, "", err
		}
		if work.SHA256(content) != stagedFiles.Str(relative) {
			return nil, "", fmt.Errorf("staged kc-binder file %s differs from stage.json", relative)
		}
	}
	data := b.Collection
	kc, err := readCollection(data, b.CollectionSHA)
	if err != nil {
		return nil, "", err
	}
	names, err := fs.Glob(b.Stage.FS(), binderRecipes+"/*.json")
	if err != nil {
		return nil, "", err
	}
	slices.Sort(names)
	var recipes []*binderRecipe
	for _, name := range names {
		if !stagedFiles.Has(name) {
			return nil, "", fmt.Errorf("binder recipe %s is not in stage.json", name)
		}
		recipe, err := readRecipe(b.Stage, name)
		if err != nil {
			return nil, "", err
		}
		for _, key := range []string{"kc_recipe", "pv_blob"} {
			if pinned := recipe.binder.Obj(key).Str("path"); !stagedFiles.Has(pinned) {
				return nil, "", fmt.Errorf("%s of binder recipe %s is not in stage.json", pinned, name)
			}
		}
		recipes = append(recipes, recipe)
	}
	rowRecord, err := b.Row.ReadFile("build.json")
	if err != nil {
		return nil, "", err
	}
	result := pyjson.New().Set("unit", "patches/hao-opencore").Set("operation", "kc-bind").Set("date", pyTime(b.Now())).
		Set("boot_kc_sha256", kc.sha256).Set("kernel_uuid", kc.kernelUUID()).Set("row_record_sha256", work.SHA256(rowRecord)).
		Set("profile_sha256", work.SHA256(b.Profile)).Set("abi_header_sha256", work.SHA256(b.Header)).Set("binder", stagedFiles).
		Set("row_bound", b.RowBound != "")
	var bound *os.Root
	if b.RowBound != "" {
		if bound, err = os.OpenRoot(b.RowBound); err != nil {
			return nil, "", err
		}
		defer bound.Close()
	}
	made := false
	defer func() {
		if err != nil && made {
			os.RemoveAll(b.Out)
		}
	}()
	finish := func(out *os.Root) ([]byte, string, error) {
		written, digests, err := filesBelow(out, ".")
		if err != nil {
			return nil, "", err
		}
		files := pyjson.New()
		for _, name := range written {
			files.Set(name, digests[name])
		}
		result.Set("files", files)
		return append(pyjson.Dumps(result, 2, false), '\n'), result.Str("mode"), nil
	}
	recipe, err := selectRecipe(recipes, kc)
	if err != nil {
		if !strings.HasPrefix(err.Error(), "MISSING") || bound == nil {
			either := ""
			if bound == nil {
				either = "; and the recorded repairs did not bind to this BootKC either"
			}
			return nil, "", fmt.Errorf("kc-binder: %w%s", err, either)
		}
		if err := os.Mkdir(b.Out, 0o755); err != nil {
			return nil, "", err
		}
		made = true
		out, err := os.OpenRoot(b.Out)
		if err != nil {
			return nil, "", err
		}
		defer out.Close()
		if err := copyTree(bound, ".", out, "."); err != nil {
			return nil, "", err
		}
		result.Set("mode", "row").Set("reason", selectMissing(recipes, kc))
		return finish(out)
	}
	patches, capture, report, err := bindRepairs(recipe, kc)
	if err != nil {
		return nil, "", err
	}
	table, err := commpageTable(recipe, kc)
	if err != nil {
		return nil, "", err
	}
	config, err := repairConfig(patches)
	if err != nil {
		return nil, "", err
	}
	referenceBytes, err := b.Row.ReadFile(configPath)
	if err != nil {
		return nil, "", err
	}
	root, _, err := patch.ReadPlist(referenceBytes)
	if err != nil {
		return nil, "", err
	}
	reference := plistList(plistGet(plistGet(root, "Kernel"), "Patch"))
	sameRepairs := reference != nil && len(reference.Items) == len(patches)
	for i := 0; sameRepairs && i < len(patches); i++ {
		sameRepairs = plistGet(reference.Items[i], "Comment") == patches[i].comment && plistGet(reference.Items[i], "Identifier") == "kernel"
	}
	if !sameRepairs {
		return nil, "", errors.New("kc-binder computed other repairs than the row holds")
	}
	wantAdd, err := patch.WritePlist(&patch.PlistArray{Items: []any{commpageAdd()}}, false)
	if err != nil {
		return nil, "", err
	}
	haveAdd, err := patch.WritePlist(sortedPlist(plistGet(plistGet(root, "Kernel"), "Add")), false)
	if err != nil || !bytes.Equal(wantAdd, haveAdd) {
		return nil, "", errors.New("kc-binder writes another IntelCommpage Kernel.Add entry than the row")
	}
	lines, err := abiLines(table)
	if err != nil {
		return nil, "", err
	}
	headerBad := headerDifferences(lines, string(b.Header), nil)
	binary, err := b.Row.ReadFile(path.Join(commpageKext, commpageBinary))
	if err != nil {
		return nil, "", err
	}
	_, _, loadTime, err := findTable(binary)
	if err != nil {
		return nil, "", err
	}
	stamped, codeBad := binary, headerBad
	var tableData []byte
	if loadTime {
		// IntelCommpage reads its collection addresses from its table: this collection's are written into it.
		layout, err := layoutOf(recipe)
		if err == nil {
			var values tableValues
			if values, err = valuesOf(table); err == nil {
				if tableData, err = tableBytes(layout, values); err == nil {
					stamped, err = stampTable(binary, layout, tableData)
				}
			}
		}
		if err != nil {
			return nil, "", fmt.Errorf("IntelCommpage.kext table: %w", err)
		}
		codeBad = headerDifferences(lines, string(b.Header), codeLines)
	}
	if bound != nil {
		boundConfig, err := bound.ReadFile(configPath)
		if err != nil {
			return nil, "", err
		}
		if !bytes.Equal(config, boundConfig) {
			return nil, "", errors.New("kc-binder config.plist differs from the recorded repairs bound to this BootKC")
		}
		differ, err := repairDifferences(patches, config, capture, kc, bound)
		if err != nil {
			return nil, "", err
		}
		more, err := bindingDifferences(patches, table, kc, profile)
		if err != nil {
			return nil, "", err
		}
		differ = append(append(differ, more...), headerBad...)
		if !bytes.Equal(stamped, binary) {
			differ = append(differ, "IntelCommpage table: this BootKC gives another table than the kext holds")
		}
		if len(differ) > 0 {
			return nil, "", errors.New("kc-binder and the recorded repairs differ for this BootKC: " + strings.Join(differ, "; "))
		}
		boundKext, err := kextFiles(bound)
		if err != nil {
			return nil, "", err
		}
		if !maps.Equal(boundKext, rowKext) {
			return nil, "", errors.New("the bound IntelCommpage.kext differs from the row")
		}
		mode = "binder"
	} else {
		if len(codeBad) > 0 {
			what := "layout"
			if loadTime {
				what = "kernel code"
			}
			return nil, "", fmt.Errorf("IntelCommpage.kext was compiled for another collection %s; rebuild it for this BootKC (src/kernel/foundation): %s",
				what, strings.Join(codeBad, "; "))
		}
		mode = "binder-only"
	}

	if err := os.Mkdir(b.Out, 0o755); err != nil {
		return nil, "", err
	}
	made = true
	out, err := os.OpenRoot(b.Out)
	if err != nil {
		return nil, "", err
	}
	defer out.Close()
	if err = out.MkdirAll("EFI/OC", 0o755); err != nil {
		return nil, "", err
	}
	if err = out.WriteFile(configPath, config, 0o644); err != nil {
		return nil, "", err
	}
	if err = copyTree(b.Row, commpageKext, out, commpageKext); err != nil {
		return nil, "", err
	}
	if copied, err2 := kextFiles(out); err2 != nil || !maps.Equal(copied, rowKext) {
		err = errors.Join(errors.New("IntelCommpage.kext changed while it was copied"), err2)
		return nil, "", err
	}
	restamped := !bytes.Equal(stamped, binary)
	if restamped {
		if err = out.WriteFile(path.Join(commpageKext, commpageBinary), stamped, 0o644); err != nil {
			return nil, "", err
		}
	}
	var tableDigest any
	if tableData != nil {
		tableDigest = work.SHA256(tableData)
	}
	result.Set("commpage_table", pyjson.New().Set("load_time", loadTime).Set("restamped", restamped).Set("sha256", tableDigest).
		Set("kext_binary_sha256", pyjson.New().Set("row", work.SHA256(binary)).Set("installed", work.SHA256(stamped))))
	captureBytes := append(pyjson.Dumps(capture, 2, false), '\n')
	if err = out.WriteFile("capture.json", captureBytes, 0o644); err != nil {
		return nil, "", err
	}
	if err = out.WriteFile("commpage-table.json", append(pyjson.Dumps(table, 1, false), '\n'), 0o644); err != nil {
		return nil, "", err
	}
	replacements, sites := []any{}, []any{}
	for _, p := range patches {
		replacements = append(replacements, pyjson.New().Set("comment", p.comment).Set("find", hex.EncodeToString(p.find)).
			Set("replace", hex.EncodeToString(p.replace)))
		sites = append(sites, pyjson.New().Set("comment", p.comment).Set("offset", hexText(uint64(bytes.Index(data, p.find)))).
			Set("length", num(uint64(len(p.find)))).Set("find_sha256", work.SHA256(p.find)).Set("replace_sha256", work.SHA256(p.replace)))
	}
	early := pyjson.New().Set("capture", capture).Set("capture_sha256", work.SHA256(captureBytes)).Set("replacements", replacements)
	result.Set("mode", mode).Set("recipe", recipe.path).Set("points", report).Set("patches", sites)
	build := pyjson.New().Set("unit", "patches/hao-opencore").Set("operation", "kc-bind").Set("mode", mode).
		Set("inputs", pyjson.New().Set("early_vm_repair", early)).
		Set("validation", "Static binding; boot of this collection is a separate check")
	if err = out.WriteFile("build.json", append(pyjson.Dumps(build, 2, false), '\n'), 0o644); err != nil {
		return nil, "", err
	}
	return finish(out)
}

// selectMissing is the binder's own words for a kernel no recipe names.
func selectMissing(recipes []*binderRecipe, kc *collection) string {
	_, err := selectRecipe(recipes, kc)
	if err == nil {
		return ""
	}
	return err.Error()
}
