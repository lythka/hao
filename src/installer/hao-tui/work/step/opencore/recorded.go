package opencore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The recorded kernel repairs bind unchanged to a collection kmutil has just linked only when every fileset member the
// repairs use is the recorded one: its header, its segment map and its bytes. The enclosing collection's UUID and the
// build folder in its prelink information differ with every link and are no address of a repair. This is
// src/repair_binding.py's bind; the profile is still made by that script when a release is prepared.

const (
	bindingRevision = 39
	// bindingSource is the script that makes a binding profile. A profile names its content, and one of another source
	// is refused, so the recipe keeps the file and this program reads it for that one comparison.
	bindingSource = "src/repair_binding.py"
	commpageKext  = "EFI/OC/Kexts/IntelCommpage.kext"
	configPath    = "EFI/OC/config.plist"
)

// memberIdentity is what the profile records of each fileset member, in its form.
func memberIdentity(data []byte) (*pyjson.Object, []string, error) {
	entries, err := filesetEntries(data, false)
	if err != nil {
		return nil, nil, err
	}
	result, names := pyjson.New(), []string{}
	for _, e := range entries {
		offset := int(e.offset)
		cmds, err := loadCommands(data, offset, false)
		if err != nil {
			return nil, nil, err
		}
		segments := []any{}
		var uuid any
		for _, c := range cmds {
			if c.cmd == lcUUID && c.size >= 24 {
				uuid = hex.EncodeToString(data[c.pos+8 : c.pos+24])
			}
			if c.cmd == lcSegment64 {
				s, err := segmentOf(data, c)
				if err != nil {
					return nil, nil, err
				}
				if !within(s.offset, s.file, len(data)) {
					return nil, nil, errors.New("Fileset segment exceeds collection")
				}
				segments = append(segments, pyjson.New().Set("name", s.name).Set("address", num(s.address)).Set("size", num(s.size)).
					Set("offset", num(s.offset)).Set("length", num(s.file)).
					Set("command_sha256", work.SHA256(data[c.pos:c.pos+c.size])).
					Set("sha256", work.SHA256(data[s.offset:s.offset+s.file])))
			}
		}
		sizeofcmds, _ := u32(data, offset+20)
		result.Set(e.name, pyjson.New().Set("address", num(e.address)).Set("offset", num(e.offset)).Set("uuid", uuid).
			Set("header_sha256", work.SHA256(data[offset:offset+32+int(sizeofcmds)])).Set("segments", segments))
		names = append(names, e.name)
	}
	if !result.Has(kernelMember) {
		return nil, nil, errors.New("Collection has no kernel fileset member")
	}
	return result, names, nil
}

// enclosingIdentity is the collection's own header and segments with its UUID blanked; the prelink information's
// bytes are not part of it.
func enclosingIdentity(data []byte) (*pyjson.Object, error) {
	cmds, err := loadCommands(data, 0, false)
	if err != nil {
		return nil, err
	}
	normalized := bytes.Clone(data)
	for _, c := range cmds {
		if c.cmd == lcUUID && c.size >= 24 {
			clear(normalized[c.pos+8 : c.pos+24])
		}
	}
	segments := []any{}
	for _, c := range cmds {
		if c.cmd != lcSegment64 {
			continue
		}
		s, err := segmentOf(data, c)
		if err != nil {
			return nil, err
		}
		if !within(s.offset, s.file, len(data)) {
			return nil, errors.New("Enclosing segment exceeds collection")
		}
		var content any
		if s.name != "__PRELINK_INFO" {
			content = work.SHA256(normalized[s.offset : s.offset+s.file])
		}
		segments = append(segments, pyjson.New().Set("name", s.name).Set("address", num(s.address)).Set("size", num(s.size)).
			Set("offset", num(s.offset)).Set("length", num(s.file)).Set("command_sha256", work.SHA256(data[c.pos:c.pos+c.size])).
			Set("sha256", content))
	}
	sizeofcmds, _ := u32(data, 20)
	return pyjson.New().Set("header_sha256", work.SHA256(normalized[:32+int(sizeofcmds)])).Set("segments", segments), nil
}

func outerUUID(data []byte) ([]byte, error) {
	cmds, err := loadCommands(data, 0, false)
	if err != nil {
		return nil, err
	}
	var found [][]byte
	for _, c := range cmds {
		if c.cmd == lcUUID && c.size >= 24 {
			found = append(found, data[c.pos+8:c.pos+24])
		}
	}
	if len(found) != 1 {
		return nil, errors.New("Collection has no unique enclosing UUID")
	}
	return found[0], nil
}

// prelinkInfo reads the collection's prelink information: the one __info section of __PRELINK_INFO.
func prelinkInfo(data []byte) (*patch.PlistDict, error) {
	cmds, err := loadCommands(data, 0, false)
	if err != nil {
		return nil, err
	}
	var regions [][]byte
	for _, c := range cmds {
		if c.cmd != lcSegment64 || c.size < 72 || cstring(data[c.pos+8:c.pos+24]) != "__PRELINK_INFO" {
			continue
		}
		count, _ := u32(data, c.pos+64)
		for i := range int(count) {
			q := c.pos + 72 + i*80
			if q+80 > c.pos+c.size {
				return nil, errors.New("Prelink sections exceed their segment command")
			}
			if cstring(data[q:q+16]) != "__info" {
				continue
			}
			length, _ := u64(data, q+40)
			offset, _ := u32(data, q+48)
			if !within(uint64(offset), length, len(data)) {
				return nil, errors.New("Prelink info exceeds collection")
			}
			regions = append(regions, data[uint64(offset):uint64(offset)+length])
		}
	}
	if len(regions) != 1 {
		return nil, errors.New("Collection has no unique prelink info plist")
	}
	blob := regions[0]
	if !bytes.HasPrefix(blob, []byte("bplist")) { // kmutil writes XML and pads the section
		blob = bytes.TrimRight(blob, "\x00")
	}
	root, _, err := patch.ReadPlist(blob)
	if err != nil {
		return nil, fmt.Errorf("Prelink info is no property list: %w", err)
	}
	info, ok := root.(*patch.PlistDict)
	if !ok {
		return nil, errors.New("Prelink info is no dictionary")
	}
	return info, nil
}

// normalizedPrelink is the prelink information with what differs from link to link taken out: the collection's own
// identity, and the build folder in front of each codeless bundle's path with the identifier that is its hash. EXPECTED,
// when given, is the profile's list of those paths.
func normalizedPrelink(data []byte, expected any) (*patch.PlistDict, error) {
	info, err := prelinkInfo(data)
	if err != nil {
		return nil, err
	}
	uuid, err := outerUUID(data)
	if err != nil {
		return nil, err
	}
	if id, _ := info.Get("_PrelinkKCID"); !bytes.Equal(asBytes(id), uuid) {
		return nil, errors.New("Prelink KC identity differs from enclosing UUID")
	}
	info.Set("_PrelinkKCID", make([]byte, 16))
	list, _ := info.Get("_PrelinkInfoDictionary")
	bundles, ok := list.(*patch.PlistArray)
	if !ok {
		return nil, errors.New("Prelink info has no list of bundles")
	}
	paths := []any{}
	const marker = "/System/Library/Extensions/"
	for index, item := range bundles.Items {
		entry, ok := item.(*patch.PlistDict)
		if !ok {
			return nil, errors.New("Prelink bundle entry is no dictionary")
		}
		value, present := entry.Get("_CodelessKextBundlePath")
		if !present {
			continue
		}
		p, ok := value.(string)
		if !ok || !strings.HasPrefix(p, "/") || !strings.Contains(p, marker) || slices.Contains(strings.Split(p, "/"), "..") {
			return nil, errors.New("Unrecognized codeless bundle path")
		}
		normalized := marker + p[strings.Index(p, marker)+len(marker):]
		want := sha256.Sum256([]byte(p))
		if id, _ := entry.Get("kOSBundleDextUniqueIdentifier"); !bytes.Equal(asBytes(id), want[:]) {
			return nil, errors.New("Codeless bundle ID is not the hash of its path")
		}
		identifier, ok := entry.Get("CFBundleIdentifier")
		if !ok {
			return nil, errors.New("Codeless bundle has no identifier")
		}
		paths = append(paths, pyjson.New().Set("index", num(uint64(index))).Set("identifier", identifier).Set("path", normalized))
		entry.Set("_CodelessKextBundlePath", normalized)
		sum := sha256.Sum256([]byte(normalized))
		entry.Set("kOSBundleDextUniqueIdentifier", sum[:])
	}
	if expected != nil && !pyjson.Equal(paths, expected) {
		return nil, errors.New("Codeless bundle path set differs from profile")
	}
	return info, nil
}

// asBytes is V when it is data; nil otherwise, which equals nothing that is checked.
func asBytes(v any) []byte {
	b, ok := v.([]byte)
	if !ok {
		return nil
	}
	return b
}

// sortedPlist is V with every dictionary's keys in order, as plistlib writes them.
func sortedPlist(v any) any {
	switch t := v.(type) {
	case *patch.PlistDict:
		order := make([]int, len(t.Keys))
		for i := range order {
			order[i] = i
		}
		slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(t.Keys[a], t.Keys[b]) })
		d := &patch.PlistDict{}
		for _, i := range order {
			d.Keys, d.Values = append(d.Keys, t.Keys[i]), append(d.Values, sortedPlist(t.Values[i]))
		}
		return d
	case *patch.PlistArray:
		a := &patch.PlistArray{Items: make([]any, len(t.Items))}
		for i, x := range t.Items {
			a.Items[i] = sortedPlist(x)
		}
		return a
	}
	return v
}

// binaryDigest is the sha256 of V as plistlib's binary form with sorted keys.
func binaryDigest(v any) (string, error) {
	b, err := patch.WritePlist(sortedPlist(v), true)
	if err != nil {
		return "", err
	}
	return work.SHA256(b), nil
}

// prelinkParts is the digest of the prelink information without its list of bundles, and each bundle's own digest.
func prelinkParts(info *patch.PlistDict) (string, map[string]string, error) {
	rest := &patch.PlistDict{}
	for i, k := range info.Keys {
		if k != "_PrelinkInfoDictionary" {
			rest.Set(k, info.Values[i])
		}
	}
	entries := map[string]string{}
	list, _ := info.Get("_PrelinkInfoDictionary")
	bundles, _ := list.(*patch.PlistArray)
	if bundles == nil {
		return "", nil, errors.New("Prelink info has no list of bundles")
	}
	for _, item := range bundles.Items {
		entry, _ := item.(*patch.PlistDict)
		if entry == nil {
			return "", nil, errors.New("Prelink bundle entry is no dictionary")
		}
		id, _ := entry.Get("CFBundleIdentifier")
		key, ok := id.(string)
		if !ok {
			return "", nil, errors.New("Prelink bundle entry has no identifier")
		}
		if _, dup := entries[key]; dup {
			return "", nil, errors.New("Duplicate prelink bundle identifier: " + key)
		}
		digest, err := binaryDigest(entry)
		if err != nil {
			return "", nil, err
		}
		entries[key] = digest
	}
	digest, err := binaryDigest(rest)
	return digest, entries, err
}

// filesBelow lists the regular files below DIR of ROOT with their digests, in Python's order of paths. A link that
// leaves ROOT is refused.
func filesBelow(root *os.Root, dir string) ([]string, map[string]string, error) {
	var names []string
	digests := map[string]string{}
	err := fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		st, err := root.Stat(p)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return nil
		}
		b, err := root.ReadFile(p)
		if err != nil {
			return err
		}
		names = append(names, p)
		digests[p] = work.SHA256(b)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(names, comparePaths)
	return names, digests, nil
}

// payloadFiles is the repair artifact as a profile lists it: its record, its configuration and IntelCommpage.kext.
func payloadFiles(artifact *os.Root) ([]string, map[string]string, error) {
	names, digests, err := filesBelow(artifact, commpageKext)
	if errors.Is(err, fs.ErrNotExist) {
		names, digests, err = nil, map[string]string{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var first []string
	for _, name := range []string{"build.json", configPath} {
		b, err := artifact.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		first, digests[name] = append(first, name), work.SHA256(b)
	}
	return append(first, names...), digests, nil
}

func sameDigests(have map[string]string, want *pyjson.Object) bool {
	if want == nil || len(have) != len(want.Keys()) {
		return false
	}
	for k, v := range have {
		if want.Get(k) != v {
			return false
		}
	}
	return true
}

// patchSite is where one recorded repair sits in a collection.
type patchSite struct {
	comment, identifier string
	offset, length      int
	find, replace       []byte
}

func (s patchSite) json() *pyjson.Object {
	return pyjson.New().Set("comment", s.comment).Set("identifier", s.identifier).Set("offset", num(uint64(s.offset))).
		Set("length", num(uint64(s.length))).Set("sha256", work.SHA256(s.find)).Set("replacement_sha256", work.SHA256(s.replace))
}

// recordedPatches picks the artifact's Kernel.Patch entries its record names: each exactly once, by comment and bytes.
func recordedPatches(record *pyjson.Object, config []byte) ([]*patch.PlistDict, error) {
	root, _, err := patch.ReadPlist(config)
	if err != nil {
		return nil, err
	}
	all := plistList(plistGet(plistGet(root, "Kernel"), "Patch"))
	if all == nil {
		return nil, errors.New("Artifact configuration has no Kernel.Patch")
	}
	repair := record.Obj("inputs").Obj("early_vm_repair")
	if repair == nil || repair.Get("replacements") == nil {
		return nil, errors.New("Artifact record has no early_vm_repair replacements")
	}
	var out []*patch.PlistDict
	for _, item := range repair.List("replacements") {
		replacement, _ := item.(*pyjson.Object)
		var matches []*patch.PlistDict
		for _, p := range all.Items {
			entry, ok := p.(*patch.PlistDict)
			if !ok {
				return nil, errors.New("Artifact Kernel.Patch entry is no dictionary")
			}
			comment, ok1 := plistGet(entry, "Comment").(string)
			find, ok2 := plistGet(entry, "Find").([]byte)
			replace, ok3 := plistGet(entry, "Replace").([]byte)
			if !ok1 || !ok2 || !ok3 {
				return nil, errors.New("Artifact Kernel.Patch entry lacks Comment, Find or Replace")
			}
			if comment == replacement.Str("comment") && hex.EncodeToString(find) == replacement.Str("find") &&
				hex.EncodeToString(replace) == replacement.Str("replace") {
				matches = append(matches, entry)
			}
		}
		if len(matches) != 1 {
			return nil, errors.New("Artifact has no unique recorded kernel repair")
		}
		out = append(out, matches[0])
	}
	return out, nil
}

// patchSites finds each recorded repair in DATA: its Find exactly once.
func patchSites(data []byte, record *pyjson.Object, config []byte) ([]patchSite, error) {
	patches, err := recordedPatches(record, config)
	if err != nil {
		return nil, err
	}
	var sites []patchSite
	for _, p := range patches {
		find, replace := plistGet(p, "Find").([]byte), plistGet(p, "Replace").([]byte)
		comment := plistGet(p, "Comment").(string)
		identifier, ok := plistGet(p, "Identifier").(string)
		if !ok {
			return nil, errors.New("Artifact Kernel.Patch entry lacks Identifier")
		}
		if len(find) == 0 || bytes.Count(data, find) != 1 {
			return nil, fmt.Errorf("Kernel repair Find is not unique: %s", comment)
		}
		sites = append(sites, patchSite{comment, identifier, bytes.Index(data, find), len(find), find, replace})
	}
	return sites, nil
}

func plistGet(v any, key string) any {
	d, ok := v.(*patch.PlistDict)
	if !ok || d == nil {
		return nil
	}
	x, _ := d.Get(key)
	return x
}

func plistList(v any) *patch.PlistArray {
	a, _ := v.(*patch.PlistArray)
	return a
}

// Recorded is one binding of the recorded repairs.
type Recorded struct {
	// Recipe is the recipe's folder; it holds the profile's producer source.
	Recipe *os.Root
	// Profile is the binding profile's bytes and Artifact the repair artifact (row kernel_repair_efi), with the whole
	// path that goes into the record.
	Profile      []byte
	Artifact     *os.Root
	ArtifactPath string
	// Collection is the Boot kernel collection's bytes, CollectionSHA its sha256 if already computed, and
	// CollectionPath its whole path, for the record.
	Collection     []byte
	CollectionSHA  string
	CollectionPath string
	// Output is a folder that does not exist yet; it exists afterwards only when everything held.
	Output string
	Now    func() time.Time
}

// pyTime is datetime.isoformat() of a time in UTC.
func pyTime(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05+00:00")
	}
	return t.Format("2006-01-02T15:04:05.000000+00:00")
}

// Bind checks the collection against the profile and writes the bound artifact: the row's files, the capture naming
// this collection, and the record. It returns the record's bytes (build.json).
func (r Recorded) Bind() (record []byte, err error) {
	v, err := pyjson.Decode(r.Profile)
	profile, _ := v.(*pyjson.Object)
	if err != nil || profile == nil {
		return nil, errors.New("Binding profile is no JSON object")
	}
	source, err := r.Recipe.ReadFile(bindingSource)
	if err != nil {
		return nil, err
	}
	producer := profile.Obj("producer")
	if producer.Str("source_sha256") != work.SHA256(source) {
		return nil, errors.New("Binding profile was generated by another producer source")
	}
	schema, _ := profile.Int("schema")
	if schema != 1 && schema != 2 {
		return nil, errors.New("Unsupported repair binding profile")
	}
	_, payload, err := payloadFiles(r.Artifact)
	if err != nil {
		return nil, err
	}
	if !sameDigests(payload, profile.Obj("payload_files")) {
		return nil, errors.New("Repair artifact payload differs from the reference profile")
	}
	referenceBytes, err := r.Artifact.ReadFile("build.json")
	if err != nil {
		return nil, err
	}
	v, err = pyjson.Decode(referenceBytes)
	reference, _ := v.(*pyjson.Object)
	if err != nil || reference == nil {
		return nil, errors.New("Repair artifact record is no JSON object")
	}
	repair := reference.Obj("inputs").Obj("early_vm_repair")
	if repair == nil || repair.Obj("capture") == nil {
		return nil, errors.New("Repair artifact record has no capture")
	}
	if !pyjson.Equal(repair.Get("capture"), profile.Get("reference_capture")) {
		return nil, errors.New("Repair capture differs from reference profile")
	}
	data := r.Collection
	actual, names, err := memberIdentity(data)
	if err != nil {
		return nil, err
	}
	recorded := profile.Obj("members")
	if recorded == nil {
		return nil, errors.New("Binding profile lists no members")
	}
	var changed []string
	for _, k := range slices.Sorted(slices.Values(append(slices.Clone(names), recorded.Keys()...))) {
		if len(changed) > 0 && changed[len(changed)-1] == k {
			continue
		}
		if !actual.Has(k) || !recorded.Has(k) || !pyjson.Equal(actual.Get(k), recorded.Get(k)) {
			changed = append(changed, k)
		}
	}
	if schema == 1 && len(changed) > 0 {
		return nil, errors.New("KC fileset binding differs: " + strings.Join(changed, ", "))
	}
	referenced := map[string]bool{}
	for _, m := range profile.List("referenced_members") {
		if s, ok := m.(string); ok {
			referenced[s] = true
		}
	}
	var used []string
	for _, k := range changed {
		if referenced[k] {
			used = append(used, k)
		}
	}
	if len(used) > 0 {
		return nil, errors.New("KC fileset binding differs in members the repairs use: " + strings.Join(used, ", "))
	}
	if len(changed) == 0 {
		enclosing, err := enclosingIdentity(data)
		if err != nil {
			return nil, err
		}
		if !pyjson.Equal(enclosing, profile.Get("enclosing")) {
			return nil, errors.New("Enclosing KC differs outside UUID/prelink metadata")
		}
	}
	if profile.Get("codeless_paths") == nil {
		return nil, errors.New("Binding profile lists no codeless bundle paths")
	}
	metadata, err := normalizedPrelink(data, profile.Get("codeless_paths"))
	if err != nil {
		return nil, err
	}
	target := r.CollectionSHA
	if target == "" {
		target = work.SHA256(data)
	}
	mode := "verified-referenced-members"
	switch {
	case target == profile.Str("reference_collection_sha256"):
		mode = "exact-reference"
	case len(changed) == 0:
		mode = "verified-metadata-baseline"
	}
	metadataDigest, err := binaryDigest(metadata)
	if err != nil {
		return nil, err
	}
	codelessChanged := []any{}
	if mode == "verified-metadata-baseline" && metadataDigest != profile.Str("prelink_sha256") {
		return nil, errors.New("Non-path prelink metadata differs from reviewed baseline")
	}
	if mode == "verified-referenced-members" {
		globals, entries, err := prelinkParts(metadata)
		if err != nil {
			return nil, err
		}
		if globals != profile.Str("prelink_globals_sha256") {
			return nil, errors.New("Prelink metadata outside the kext list differs from the reviewed baseline")
		}
		reviewed := profile.Obj("prelink_entries")
		if reviewed == nil {
			return nil, errors.New("Binding profile lists no prelink entries")
		}
		keys := reviewed.Keys()
		for k := range entries {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var usedEntries []string
		for _, k := range slices.Compact(keys) {
			if have, ok := entries[k]; ok && reviewed.Get(k) == have {
				continue
			}
			// Members the repairs use keep their exact prelink entry; any other bundle's entry may differ.
			if referenced[k] {
				usedEntries = append(usedEntries, k)
			}
			if !slices.Contains(changed, k) {
				codelessChanged = append(codelessChanged, k)
			}
		}
		if len(usedEntries) > 0 {
			return nil, errors.New("Prelink entries differ for members the repairs use: " + strings.Join(usedEntries, ", "))
		}
	}
	config, err := r.Artifact.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	sites, err := patchSites(data, reference, config)
	if err != nil {
		return nil, err
	}
	siteList := []any{}
	for _, s := range sites {
		siteList = append(siteList, s.json())
	}
	if !pyjson.Equal(siteList, profile.Get("patches")) {
		return nil, errors.New("Kernel repair patch sites differ from reference")
	}
	for _, item := range profile.List("contexts") {
		context, _ := item.(*pyjson.Object)
		start, ok1 := context.Int("offset")
		length, ok2 := context.Int("length")
		if !ok1 || !ok2 || start < 0 || length < 0 || !within(uint64(start), uint64(length), len(data)) ||
			work.SHA256(data[start:start+length]) != context.Str("sha256") {
			return nil, errors.New("Captured repair context differs: " + context.Str("name"))
		}
	}

	// Everything held. Only what the installation of the repairs reads is copied: no donor files, no trace patches.
	if err := os.Mkdir(r.Output, 0o755); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(r.Output)
		}
	}()
	out, err := os.OpenRoot(r.Output)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	write := func(name string, content []byte, mode fs.FileMode) error {
		if err := out.MkdirAll(path.Dir(name), 0o755); err != nil {
			return err
		}
		return out.WriteFile(name, content, mode)
	}
	for _, name := range profile.Obj("payload_files").Keys() {
		st, err := r.Artifact.Stat(name)
		if err != nil {
			return nil, err
		}
		content, err := r.Artifact.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if work.SHA256(content) != payload[name] {
			return nil, fmt.Errorf("%s changed while it was read", name)
		}
		if err := write(name, content, st.Mode().Perm()); err != nil {
			return nil, err
		}
	}
	if err := write("binding-profile.json", r.Profile, 0o644); err != nil {
		return nil, err
	}
	capture := repair.Obj("capture")
	capture.Set("collection_sha256", target)
	repair.Set("collection_path", r.CollectionPath)
	captureBytes := append(pyjson.Dumps(capture, 2, false), '\n')
	if err := write("capture.json", captureBytes, 0o644); err != nil {
		return nil, err
	}
	repair.Set("capture_path", filepath.Join(r.Output, "capture.json"))
	repair.Set("capture_sha256", work.SHA256(captureBytes))
	if err := write("reference-build.json", referenceBytes, 0o644); err != nil {
		return nil, err
	}
	unchanged := pyjson.New()
	for _, k := range profile.Obj("payload_files").Keys() {
		if k != "build.json" {
			unchanged.Set(k, profile.Obj("payload_files").Get(k))
		}
	}
	changedList := []any{}
	for _, k := range changed {
		changedList = append(changedList, k)
	}
	inputs := pyjson.New().Set("early_vm_repair", repair)
	result := pyjson.New().Set("inputs", inputs).Set("unit", "src/kernel/fixes").Set("revision", num(bindingRevision)).
		Set("commit", producer.Get("commit")).Set("dirty", producer.Get("dirty")).
		Set("operation", "bind-kernel-repairs").Set("date", pyTime(r.Now()))
	// The original capture stays in the proof; it is not shown as a new trace.
	inputs.Set("repair_binding", pyjson.New().
		Set("metadata_collection_sha256", profile.Get("metadata_collection_sha256")).
		Set("normalized_prelink_sha256", metadataDigest).
		Set("binding_mode", mode).
		Set("producer", producer).Set("runtime_source_sha256", work.SHA256(source)).
		Set("profile_sha256", work.SHA256(r.Profile)).Set("reference_artifact", r.ArtifactPath).
		Set("reference_record_sha256", work.SHA256(referenceBytes)).
		Set("reference_capture_sha256", profile.Get("reference_capture_sha256")).
		Set("reference_collection_sha256", profile.Get("reference_collection_sha256")).
		Set("target_collection_sha256", target).Set("fileset_members", num(uint64(len(names)))).
		Set("changed_unreferenced_members", changedList).Set("changed_metadata_only", codelessChanged).
		Set("referenced_members", profile.Get("referenced_members")).
		Set("patches", profile.Get("patches")).Set("unchanged_payload_files", unchanged))
	result.Set("validation", "Static binding verified; boot of this collection is not yet tested")
	written, digests, err := filesBelow(out, ".")
	if err != nil {
		return nil, err
	}
	files := pyjson.New()
	for _, name := range written {
		if name != "build.json" { // the row's record, which this one replaces
			files.Set(name, digests[name])
		}
	}
	result.Set("files", files)
	record = append(pyjson.Dumps(result, 2, false), '\n')
	if err := write("build.json", record, 0o644); err != nil {
		return nil, err
	}
	return record, nil
}
