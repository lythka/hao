package opencore

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The binder computes the Darwin 27 early-VM kernel repairs and IntelCommpage's address table for one Boot kernel
// collection (src/kernel/kc-binder/src/kcbind.py). Every point of its recipe is placed through the fileset member's
// own segments. Before a patch is made its bytes must match the recipe under its mask, every relocated field must reach
// the recorded target, and every Find must occur exactly once in the collection, at the point it was computed for.

// bindError is a collection that does not satisfy the recipe; the message names the point.
type bindError struct{ text string }

func (e *bindError) Error() string { return e.text }

func refuse(format string, args ...any) error { return &bindError{fmt.Sprintf(format, args...)} }

// member is one fileset entry with its segments in the order of its load commands.
type member struct {
	name     string
	address  uint64
	offset   uint64
	uuid     []byte
	segments []segment
}

func (m *member) segment(name string) *segment {
	for i := range m.segments {
		if m.segments[i].name == name {
			return &m.segments[i]
		}
	}
	return nil
}

func (m *member) addressOf(name string, offset uint64) (uint64, error) {
	s := m.segment(name)
	if s == nil {
		return 0, refuse("%s has no segment %s", m.name, name)
	}
	if offset >= s.size {
		return 0, refuse("%s %s+%#x is outside the segment (%#x)", m.name, name, offset, s.size)
	}
	return s.address + offset, nil
}

// fileoff is where LENGTH bytes at address VA are in the file: inside one segment's file bytes.
func (m *member) fileoff(va, length uint64) (uint64, error) {
	for _, s := range m.segments {
		if s.address <= va && va-s.address <= s.file && length <= s.file-(va-s.address) {
			return s.offset + va - s.address, nil
		}
	}
	return 0, refuse("%s: %#x+%d is not backed by file bytes", m.name, va, length)
}

// collection is a Boot kernel collection as the binder reads it.
type collection struct {
	data    []byte
	sha256  string
	members map[string]*member
	kernel  *member
}

func readCollection(data []byte, sum string) (*collection, error) {
	entries, err := filesetEntries(data, true)
	if err != nil {
		return nil, &bindError{err.Error()}
	}
	if sum == "" {
		sum = work.SHA256(data)
	}
	kc := &collection{data: data, sha256: sum, members: map[string]*member{}}
	for _, e := range entries {
		m := &member{name: e.name, address: e.address, offset: e.offset}
		cmds, err := loadCommands(data, int(e.offset), true)
		if err != nil {
			return nil, &bindError{err.Error()}
		}
		for _, c := range cmds {
			switch c.cmd {
			case lcSegment64:
				s, err := segmentOf(data, c)
				if err != nil {
					return nil, &bindError{err.Error()}
				}
				if m.segment(s.name) != nil {
					return nil, refuse("%s: duplicate segment %s", e.name, s.name)
				}
				if !within(s.offset, s.file, len(data)) {
					return nil, refuse("%s: segment %s is not inside the collection", e.name, s.name)
				}
				m.segments = append(m.segments, s)
			case lcUUID:
				if c.size >= 24 {
					m.uuid = data[c.pos+8 : c.pos+24]
				}
			}
		}
		kc.members[e.name] = m
	}
	if kc.kernel = kc.members[kernelMember]; kc.kernel == nil {
		return nil, refuse("the collection has no com.apple.kernel fileset entry")
	}
	return kc, nil
}

func (kc *collection) member(name string) (*member, error) {
	m := kc.members[name]
	if m == nil {
		return nil, refuse("the collection has no fileset member %s", name)
	}
	return m, nil
}

func (kc *collection) kernelUUID() any {
	if kc.kernel.uuid == nil {
		return nil
	}
	return hex.EncodeToString(kc.kernel.uuid)
}

var darwinVersion = regexp.MustCompile(`Darwin Kernel Version ([0-9]+\.[0-9]+\.[0-9]+):`)

func (kc *collection) darwin() (string, error) {
	found := map[string]bool{}
	for _, s := range kc.kernel.segments {
		for _, m := range darwinVersion.FindAllSubmatch(kc.data[s.offset:s.offset+s.file], -1) {
			found[string(m[1])] = true
		}
	}
	if len(found) != 1 {
		return "", refuse("kernel member has %d distinct Darwin versions", len(found))
	}
	for v := range found {
		return v, nil
	}
	panic("unreachable")
}

// bound is a recipe point placed in one collection.
type bound struct {
	member  *member
	segment string
	offset  uint64
	address uint64
}

// place puts POINT ({member, segment, offset}) into KC; a point without a member is the kernel's, or MEMBER's.
func (kc *collection) place(point *pyjson.Object, memberName string) (bound, error) {
	if point == nil {
		return bound{}, refuse("a point of the recipe is missing")
	}
	if point.Has("member") {
		memberName = point.Str("member")
	}
	if memberName == "" {
		memberName = kernelMember
	}
	m, err := kc.member(memberName)
	if err != nil {
		return bound{}, err
	}
	offset, err := parseAddress(point.Get("offset"))
	if err != nil {
		return bound{}, &bindError{err.Error()}
	}
	b := bound{member: m, segment: point.Str("segment"), offset: offset}
	b.address, err = m.addressOf(b.segment, offset)
	return b, err
}

func (b bound) read(kc *collection, length uint64) (uint64, []byte, error) {
	start, err := b.member.fileoff(b.address, length)
	if err != nil {
		return 0, nil, err
	}
	return start, kc.data[start : start+length], nil
}

func (b bound) where() *pyjson.Object {
	return pyjson.New().Set("member", b.member.name).Set("segment", b.segment).Set("offset", hexText(b.offset)).
		Set("address", hexText(b.address))
}

// checkCode reads CHECK's length at POINT, compares the bytes under the mask and follows every relocated field to its
// recorded target.
func (kc *collection) checkCode(item string, point *pyjson.Object, memberName string, check *pyjson.Object) (bound, uint64, []byte, error) {
	b, err := kc.place(point, memberName)
	if err != nil {
		return b, 0, nil, err
	}
	n, ok := check.Int("length")
	mask, err := hex.DecodeString(check.Str("mask"))
	if !ok || n < 0 || err != nil {
		return b, 0, nil, refuse("%s: the recipe's length or mask cannot be read", item)
	}
	length := uint64(n)
	if uint64(len(mask)) != length {
		return b, 0, nil, refuse("%s: recipe mask has %d bytes, length is %d", item, len(mask), length)
	}
	start, raw, err := b.read(kc, length)
	if err != nil {
		return b, 0, nil, err
	}
	masked := make([]byte, len(raw))
	for i := range raw {
		masked[i] = raw[i] & mask[i]
	}
	if work.SHA256(masked) != check.Str("masked_sha256") {
		return b, 0, nil, refuse("%s: bytes at %#x differ from the recipe (masked)", item, b.address)
	}
	if check.Get("fields") == nil {
		return b, 0, nil, refuse("%s: the recipe lists no fields", item)
	}
	for _, f := range check.List("fields") {
		field, _ := f.(*pyjson.Object)
		at, ok1 := field.Int("at")
		end, ok2 := field.Int("end")
		if !ok1 || !ok2 || at < 0 || end < 0 {
			return b, 0, nil, refuse("%s: a field of the recipe cannot be read", item)
		}
		for i := uint64(at); i < min(uint64(at)+4, length); i++ {
			if mask[i] != 0 {
				return b, 0, nil, refuse("%s: field +%#x is not masked", item, at)
			}
		}
		position, err := b.member.fileoff(b.address+uint64(at), 4)
		if err != nil {
			return b, 0, nil, err
		}
		target := b.address + uint64(end) + uint64(int64(int32(binary.LittleEndian.Uint32(kc.data[position:]))))
		expected, err := kc.place(field.Obj("target"), "")
		if err != nil {
			return b, 0, nil, err
		}
		if target != expected.address {
			name := field.Str("name")
			if name == "" {
				name = "its target"
			}
			return b, 0, nil, refuse("%s: field +%#x reaches %#x, not %s %#x", item, at, target, name, expected.address)
		}
	}
	return b, start, raw, nil
}

// binderRecipe is a binder recipe with the kc-recipe.json and the PV blob it names, each checked by its sha256.
type binderRecipe struct {
	path     string // in the stage
	binder   *pyjson.Object
	kcRecipe *pyjson.Object
	blob     *pyjson.Object
	early    *pyjson.Object
	template *pyjson.Object
}

func readObject(root *os.Root, name string) (*pyjson.Object, []byte, error) {
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, nil, err
	}
	v, err := pyjson.Decode(data)
	o, _ := v.(*pyjson.Object)
	if err != nil || o == nil {
		return nil, nil, fmt.Errorf("%s is no JSON object", name)
	}
	return o, data, nil
}

func readRecipe(stage *os.Root, name string) (*binderRecipe, error) {
	r := &binderRecipe{path: name}
	var err error
	if r.binder, _, err = readObject(stage, name); err != nil {
		return nil, err
	}
	if n, _ := r.binder.Int("format"); n != 1 {
		return nil, refuse("%s: unsupported binder recipe format", name)
	}
	pinned := func(key string) (*pyjson.Object, error) {
		reference := r.binder.Obj(key)
		o, data, err := readObject(stage, reference.Str("path"))
		if err != nil {
			return nil, err
		}
		if work.SHA256(data) != reference.Str("sha256") {
			return nil, refuse("%s differs from the sha256 the binder recipe names", reference.Str("path"))
		}
		return o, nil
	}
	if r.kcRecipe, err = pinned("kc_recipe"); err != nil {
		return nil, err
	}
	if r.blob, err = pinned("pv_blob"); err != nil {
		return nil, err
	}
	r.early, r.template = r.kcRecipe.Obj("definitions").Obj("early-vm.json"), r.kcRecipe.Obj("early_vm_template")
	if r.early == nil || r.template == nil {
		return nil, refuse("%s: the kc-recipe has no early-VM definitions", name)
	}
	return r, nil
}

// selectRecipe is the one recipe for the collection's kernel; a message that starts with MISSING says there is none.
func selectRecipe(recipes []*binderRecipe, kc *collection) (*binderRecipe, error) {
	uuid := kc.kernelUUID()
	var found []*binderRecipe
	for _, r := range recipes {
		if r.kcRecipe.Get("kernel_uuid") == uuid {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		name := "None"
		if uuid != nil {
			name = uuid.(string)
		}
		return nil, refuse("MISSING: %d binder recipes for kernel %s", len(found), name)
	}
	return found[0], nil
}

// linkBlob is the PV code for ORIGIN with every rel32 fixup filled: symbol - (origin + at + 4).
func linkBlob(blob *pyjson.Object, origin uint64, addresses map[string]uint64) ([]byte, error) {
	code, err := hex.DecodeString(blob.Str("code"))
	if err != nil {
		return nil, refuse("PV blob code is not hex")
	}
	for _, f := range blob.List("fixups") {
		fixup, _ := f.(*pyjson.Object)
		at, ok := fixup.Int("at")
		symbol := fixup.Str("symbol")
		address, known := addresses[symbol]
		if !known {
			return nil, refuse("PV blob needs %s", symbol)
		}
		if !ok || at < 0 || int(at)+4 > len(code) || !bytes.Equal(code[at:at+4], make([]byte, 4)) {
			return nil, refuse("PV blob fixup +%#x is not zero in the template", at)
		}
		value := int64(address - (origin + uint64(at) + 4))
		if value < -1<<31 || value >= 1<<31 {
			return nil, refuse("PV blob fixup %s is out of rel32 range", symbol)
		}
		binary.LittleEndian.PutUint32(code[at:], uint32(int32(value)))
	}
	return code, nil
}

var repairComments = map[string]string{
	"site":       "Initialize early VM range before reservation",
	"range_call": "Pass early kernel-map reservation bounds in ascending order",
	"pv_code":    "Preserve bootstrap physical-page aliases: code",
	"pv_hook":    "Preserve bootstrap physical-page aliases: registration",
}

var registers = map[string]byte{"rax": 0, "rcx": 1, "rdx": 2, "rbx": 3, "rsp": 4, "rbp": 5, "rsi": 6, "rdi": 7,
	"r8": 8, "r9": 9, "r10": 10, "r11": 11, "r12": 12, "r13": 13, "r14": 14, "r15": 15}

func mov(source, destination string) ([]byte, error) {
	src, ok1 := registers[source]
	dst, ok2 := registers[destination]
	if !ok1 || !ok2 {
		return nil, refuse("range_call: %s or %s is no register", source, destination)
	}
	return []byte{0x48 | ((src >> 3) << 2) | (dst >> 3), 0x89, 0xc0 | ((src & 7) << 3) | (dst & 7)}, nil
}

// rel32 is DESTINATION as seen from the end of an instruction at NEXT; the kernel's code and data are within 2 GiB.
func rel32(destination, next uint64) ([]byte, error) {
	d := int64(destination - next)
	if d < -1<<31 || d >= 1<<31 {
		return nil, refuse("site: %#x is out of reach of the initializer", destination)
	}
	return binary.LittleEndian.AppendUint32(nil, uint32(int32(d))), nil
}

// siteCode is the early VM initializer: pmap_virtual_space, the reservations, the stolen-data base, ret.
func siteCode(site uint64, originalLength int, addresses map[string]uint64, reservations *pyjson.Object) ([]byte, error) {
	var code []byte
	var failed error
	relative := func(prefix []byte, name string, suffix []byte) {
		destination, ok := addresses[name]
		if !ok && failed == nil {
			failed = refuse("site: the recipe has no address %s", name)
		}
		d, err := rel32(destination, site+uint64(len(code)+len(prefix)+4+len(suffix)))
		if err != nil && failed == nil {
			failed = err
		}
		code = append(append(append(code, prefix...), d...), suffix...)
	}
	code = append(code, 0x50) // push rax: startup callbacks enter with rsp % 16 == 8
	relative([]byte{0x48, 0x8d, 0x3d}, "virtual_space_start", nil)
	relative([]byte{0x48, 0x8d, 0x35}, "virtual_space_end", nil)
	relative([]byte{0xe8}, "pmap_virtual_space", nil)
	code = append(code, 0x58) // pop rax
	var total uint64
	for _, name := range reservations.Keys() {
		size, ok := reservations.Int(name)
		if !ok || size < 0 || size > 0xffffffff {
			return nil, refuse("site: reservation %s is no 32-bit size", name)
		}
		total += uint64(size)
		relative([]byte{0x48, 0xc7, 0x05}, name, binary.LittleEndian.AppendUint32(nil, uint32(size)))
	}
	if total > 0xffffffff {
		return nil, refuse("site: the reservations are no 32-bit size")
	}
	code = append(code, 0xb8, 0xff, 0x0f, 0x00, 0x00) // eax = page mask
	relative([]byte{0x48, 0x03, 0x05}, "virtual_space_start", nil)
	branch := len(code)
	code = append(code, 0x72, 0x00)                         // jc overflow
	code = append(code, 0x48, 0x25, 0x00, 0xf0, 0xff, 0xff) // round up to 4 KiB
	relative([]byte{0x48, 0x89, 0x05}, "map_stolen_data", nil)
	code = append(append(code, 0x48, 0x05), binary.LittleEndian.AppendUint32(nil, uint32(total))...)
	relative([]byte{0x48, 0x89, 0x05}, "virtual_space_start", nil)
	code = append(code, 0xc3) // ret
	code[branch+1] = byte(len(code) - (branch + 2))
	code = append(code, 0x0f, 0x0b) // overflow stays fatal
	if failed != nil {
		return nil, failed
	}
	if len(code) > originalLength {
		return nil, refuse("site: the repair does not fit the initializer")
	}
	return append(code, bytes.Repeat([]byte{0x90}, originalLength-len(code))...), nil
}

// kernelPatch is one OpenCore Kernel.Patch entry.
type kernelPatch struct {
	comment       string
	find, replace []byte
	darwin        string
}

// plist is the entry with its keys in order, as plistlib writes them.
func (p kernelPatch) plist() *patch.PlistDict {
	d := &patch.PlistDict{}
	for _, kv := range []struct {
		k string
		v any
	}{{"Arch", "x86_64"}, {"Base", ""}, {"Comment", p.comment}, {"Count", int64(1)}, {"Enabled", true}, {"Find", p.find},
		{"Identifier", "kernel"}, {"Limit", int64(0)}, {"Mask", []byte{}}, {"MaxKernel", p.darwin}, {"MinKernel", p.darwin},
		{"Replace", p.replace}, {"ReplaceMask", []byte{}}, {"Skip", int64(0)}} {
		d.Set(kv.k, kv.v)
	}
	return d
}

func commpageAdd() *patch.PlistDict {
	d := &patch.PlistDict{}
	for _, kv := range [][2]string{{"Arch", "x86_64"}, {"BundlePath", "IntelCommpage.kext"}, {"Comment", "Darwin 27 Intel compatibility"}} {
		d.Set(kv[0], kv[1])
	}
	d.Set("Enabled", true)
	for _, kv := range [][2]string{{"ExecutablePath", "Contents/MacOS/IntelCommpage"}, {"MaxKernel", "27.99.99"},
		{"MinKernel", "27.0.0"}, {"PlistPath", "Contents/Info.plist"}} {
		d.Set(kv[0], kv[1])
	}
	return d
}

// repairConfig is the repair artifact's EFI/OC/config.plist: the patches and IntelCommpage's Kernel.Add entry.
func repairConfig(patches []kernelPatch) ([]byte, error) {
	list := &patch.PlistArray{}
	for _, p := range patches {
		list.Items = append(list.Items, p.plist())
	}
	kernel := &patch.PlistDict{}
	kernel.Set("Add", &patch.PlistArray{Items: []any{commpageAdd()}})
	kernel.Set("Patch", list)
	root := &patch.PlistDict{}
	root.Set("Kernel", kernel)
	return patch.WritePlist(root, false)
}

func hexLength(o *pyjson.Object, key string) int64 { return int64(len(o.Str(key)) / 2) }

// placeAll places every point of GROUP, in its order.
func (kc *collection) placeAll(group *pyjson.Object) (map[string]uint64, []string, error) {
	if group == nil {
		return nil, nil, refuse("the recipe lacks a list of addresses")
	}
	out := map[string]uint64{}
	for _, k := range group.Keys() {
		b, err := kc.place(group.Obj(k), "")
		if err != nil {
			return nil, nil, err
		}
		out[k] = b.address
	}
	return out, group.Keys(), nil
}

func hexAddresses(values map[string]uint64, order []string) *pyjson.Object {
	o := pyjson.New()
	for _, k := range order {
		o.Set(k, hexText(values[k]))
	}
	return o
}

// bindRepairs computes the Kernel.Patch entries, the early-VM capture they come from, and a report for each point.
func bindRepairs(recipe *binderRecipe, kc *collection) ([]kernelPatch, *pyjson.Object, *pyjson.Object, error) {
	fail := func(err error) ([]kernelPatch, *pyjson.Object, *pyjson.Object, error) { return nil, nil, nil, err }
	if uuid := kc.kernelUUID(); uuid == nil || uuid != recipe.kcRecipe.Get("kernel_uuid") {
		return fail(refuse("the collection kernel is not the kc-recipe kernel"))
	}
	early, template, checks := recipe.early, recipe.template, recipe.binder.Obj("code")
	darwin, err := kc.darwin()
	if err != nil {
		return fail(err)
	}
	if darwin != recipe.binder.Str("darwin_version") {
		return fail(refuse("kernel member is Darwin %s, the recipe is for %s", darwin, recipe.binder.Str("darwin_version")))
	}
	call, aliases := template.Obj("range_call"), template.Obj("pv_aliases")
	if call == nil || aliases.Obj("hook") == nil || aliases.Obj("cave") == nil || checks == nil {
		return fail(refuse("the kc-recipe template or the binder recipe's code checks are incomplete"))
	}
	type read struct {
		address, offset uint64
		raw             []byte
	}
	report, reads := pyjson.New(), map[string]read{}
	for _, item := range []struct {
		name   string
		length int64
	}{{"site", hexLength(template, "original")}, {"range_call", hexLength(call, "original")}, {"pv_hook", hexLength(aliases.Obj("hook"), "original")}} {
		check := checks.Obj(item.name)
		if n, ok := check.Int("length"); !ok || n != item.length {
			return fail(refuse("%s: binder recipe length differs from the kc-recipe template", item.name))
		}
		b, start, raw, err := kc.checkCode(item.name, early.Obj(item.name), "", check)
		if err != nil {
			return fail(err)
		}
		reads[item.name] = read{b.address, start, raw}
		report.Set(item.name, b.where().Set("length", num(uint64(item.length))).Set("fileoff", hexText(start)).
			Set("fields", num(uint64(len(check.List("fields"))))))
	}
	addresses, order, err := kc.placeAll(early.Obj("addresses"))
	if err != nil {
		return fail(err)
	}
	pvAddresses, pvOrder, err := kc.placeAll(early.Obj("pv_addresses"))
	if err != nil {
		return fail(err)
	}
	for _, group := range []string{"addresses", "pv_addresses"} {
		for _, k := range early.Obj(group).Keys() {
			b, _ := kc.place(early.Obj(group).Obj(k), "")
			report.Set(group+"."+k, b.where())
		}
	}

	cave := early.Obj("pv_cave")
	capacity, ok1 := cave.Int("capacity")
	tail, ok2 := cave.Int("tail")
	if !ok1 || !ok2 || capacity < 0 || tail < 0 {
		return fail(refuse("pv_cave: the kc-recipe gives no capacity and tail"))
	}
	if n, ok := checks.Obj("pv_cave_tail").Int("length"); !ok || n != tail {
		return fail(refuse("pv_cave_tail: binder recipe length differs from kc-recipe tail"))
	}
	caveBound, err := kc.place(cave, "")
	if err != nil {
		return fail(err)
	}
	caveStart, caveBytes, err := caveBound.read(kc, uint64(capacity+tail))
	if err != nil {
		return fail(err)
	}
	if !bytes.Equal(caveBytes[:capacity], make([]byte, capacity)) {
		return fail(refuse("pv_cave: %d bytes at %#x are not zero padding", capacity, caveBound.address))
	}
	tailPoint := pyjson.New().Set("segment", cave.Get("segment")).Set("offset", hexText(caveBound.offset+uint64(capacity)))
	if _, _, _, err := kc.checkCode("pv_cave_tail", tailPoint, "", checks.Obj("pv_cave_tail")); err != nil {
		return fail(err)
	}
	report.Set("pv_cave", caveBound.where().Set("capacity", num(uint64(capacity))).Set("tail", num(uint64(tail))).
		Set("fileoff", hexText(caveStart)))

	site, rangeCall, hook := reads["site"], reads["range_call"], reads["pv_hook"]
	capture := pyjson.Clone(template).(*pyjson.Object)
	capture.Set("kernel_uuid", recipe.kcRecipe.Get("kernel_uuid")).Set("collection_sha256", kc.sha256).
		Set("darwin_version", darwin).Set("site_address", hexText(site.address)).Set("site_offset", hexText(site.offset)).
		Set("original", hex.EncodeToString(site.raw)).Set("addresses", hexAddresses(addresses, order))
	capture.Obj("range_call").Set("address", hexText(rangeCall.address)).Set("offset", hexText(rangeCall.offset)).
		Set("original", hex.EncodeToString(rangeCall.raw))
	capture.Obj("pv_aliases").Obj("hook").Set("address", hexText(hook.address)).Set("offset", hexText(hook.offset)).
		Set("original", hex.EncodeToString(hook.raw))
	capture.Obj("pv_aliases").Obj("cave").Set("address", hexText(caveBound.address)).Set("offset", hexText(caveStart)).
		Set("original", hex.EncodeToString(caveBytes))
	capture.Obj("pv_aliases").Set("addresses", hexAddresses(pvAddresses, pvOrder))
	capture.Set("evidence", pyjson.New().Set("source", template.Get("evidence")).
		Set("port", "kernel-fixes port-profile: positions from kc-recipe.json, bytes from the Boot KC"))

	reservations := template.Obj("reservations")
	if reservations == nil {
		return fail(refuse("site: the kc-recipe template has no reservations"))
	}
	code, err := siteCode(site.address, len(site.raw), addresses, reservations)
	if err != nil {
		return fail(err)
	}
	patches := []kernelPatch{{repairComments["site"], site.raw, code, darwin}}
	wrongA, err1 := mov(call.Str("upper"), "rsi")
	wrongB, err2 := mov(call.Str("lower"), "rdx")
	rightA, err3 := mov(call.Str("lower"), "rsi")
	rightB, err4 := mov(call.Str("upper"), "rdx")
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return fail(refuse("range_call: the kc-recipe names no registers"))
	}
	wrong, right := append(wrongA, wrongB...), append(rightA, rightB...)
	if !bytes.HasPrefix(rangeCall.raw, wrong) {
		return fail(refuse("range_call: the call does not pass reversed bounds"))
	}
	patches = append(patches, kernelPatch{repairComments["range_call"], rangeCall.raw, append(right, rangeCall.raw[len(wrong):]...), darwin})
	pv, err := linkBlob(recipe.blob, caveBound.address, pvAddresses)
	if err != nil {
		return fail(err)
	}
	if int64(len(pv)) > capacity {
		return fail(refuse("pv_cave: the PV code exceeds the padding"))
	}
	patches = append(patches, kernelPatch{repairComments["pv_code"], caveBytes, append(pv, caveBytes[len(pv):]...), darwin})
	size, ok := aliases.Obj("hook").Int("overwrite_size")
	if !ok || len(hook.raw) == 0 || hook.raw[0] != 0xe8 || size < 5 || size > int64(len(hook.raw)) {
		return fail(refuse("pv_hook: the registration point is not a call"))
	}
	displacement, err := rel32(caveBound.address, hook.address+5)
	if err != nil {
		return fail(refuse("pv_hook: the PV code is out of reach of the registration point"))
	}
	replacement := append(append([]byte{0xe8}, displacement...), bytes.Repeat([]byte{0x90}, int(size)-5)...)
	patches = append(patches, kernelPatch{repairComments["pv_hook"], hook.raw, append(replacement, hook.raw[size:]...), darwin})

	for i, offset := range []uint64{site.offset, rangeCall.offset, caveStart, hook.offset} {
		p := patches[i]
		if len(p.replace) != len(p.find) {
			return fail(refuse("%s: Replace and Find lengths differ", p.comment))
		}
		if len(p.find) == 0 || bytes.Count(kc.data, p.find) != 1 || uint64(bytes.Index(kc.data, p.find)) != offset {
			return fail(refuse("%s: Find is not unique in the collection at its point", p.comment))
		}
	}
	return patches, capture, report, nil
}

// commpageTable is the collection addresses and bytes IntelCommpage is compiled against (commpage_abi.hpp), each with
// its point.
func commpageTable(recipe *binderRecipe, kc *collection) (*pyjson.Object, error) {
	spec := recipe.binder.Obj("commpage")
	symbolPoints := spec.Obj("symbols")
	if spec == nil || symbolPoints == nil || spec.Obj("iosurface") == nil || spec.Obj("reads") == nil {
		return nil, refuse("the binder recipe has no IntelCommpage points")
	}
	table := pyjson.New().Set("required", slices.Clone(spec.List("required")))
	symbols := pyjson.New()
	table.Set("symbols", symbols).Set("alias_slots", []any{}).Set("map_slots", []any{}).Set("hooks", []any{})
	for _, name := range symbolPoints.Keys() {
		b, err := kc.place(symbolPoints.Obj(name), "")
		if err != nil {
			return nil, err
		}
		symbols.Set(name, b.where())
	}
	for _, key := range []string{"alias_slots", "map_slots"} {
		slots := []any{}
		for _, n := range spec.List(key) {
			name, _ := n.(string)
			b, err := kc.place(symbolPoints.Obj(name), "")
			if err != nil {
				return nil, err
			}
			slots = append(slots, b.where().Set("name", name))
		}
		table.Set(key, slots)
	}
	hooks := []any{}
	for _, h := range spec.List("hooks") {
		hook, _ := h.(*pyjson.Object)
		b, _, raw, err := kc.checkCode("commpage hook "+hook.Str("name"), hook, "", hook)
		if err != nil {
			return nil, err
		}
		hooks = append(hooks, b.where().Set("name", hook.Get("name")).Set("original", hex.EncodeToString(raw)))
	}
	table.Set("hooks", hooks)
	io := spec.Obj("iosurface")
	m, err := kc.member(io.Str("member"))
	if err != nil {
		return nil, err
	}
	if io.Obj("entry") == nil {
		return nil, refuse("the binder recipe has no IOSurface entry")
	}
	entryPoint := pyjson.Clone(io.Obj("entry")).(*pyjson.Object).Set("member", io.Str("member"))
	entry, _, prefix, err := kc.checkCode("IOSurface entry", entryPoint, "", io.Obj("entry"))
	if err != nil {
		return nil, err
	}
	if m.uuid == nil || kc.kernel.uuid == nil {
		return nil, refuse("the kernel or %s has no UUID", m.name)
	}
	table.Set("iosurface", pyjson.New().Set("member", m.name).Set("header", hexText(m.address)).
		Set("uuid", hex.EncodeToString(m.uuid)).Set("entry", entry.where()).Set("prefix", hex.EncodeToString(prefix)))
	table.Set("kernel", pyjson.New().Set("header", hexText(kc.kernel.address)).Set("uuid", hex.EncodeToString(kc.kernel.uuid)))
	for _, key := range []string{"user_trap", "csr_get_active_config"} {
		read := spec.Obj("reads").Obj(key)
		name := read.Str("symbol")
		length, ok := read.Int("length")
		b, err := kc.place(symbolPoints.Obj(name), "")
		if err != nil {
			return nil, err
		}
		if !ok || length < 0 {
			return nil, refuse("%s: the binder recipe gives no length", key)
		}
		_, raw, err := b.read(kc, uint64(length))
		if err != nil {
			return nil, err
		}
		table.Set(key, b.where().Set("symbol", name).Set("bytes", hex.EncodeToString(raw)))
	}
	return table, nil
}

// tableAddress is one collection address of the ABI header as a binding profile records it.
type tableAddress struct {
	member, segment string
	offset          uint64
}

// tableAddresses is every collection address in the ABI header with its member, segment and file offset.
func tableAddresses(table *pyjson.Object, kc *collection) (map[uint64]tableAddress, error) {
	var points []*pyjson.Object
	for _, n := range table.List("required") {
		name, _ := n.(string)
		points = append(points, table.Obj("symbols").Obj(name))
	}
	for _, key := range []string{"alias_slots", "map_slots", "hooks"} {
		for _, p := range table.List(key) {
			points = append(points, p.(*pyjson.Object))
		}
	}
	points = append(points, table.Obj("iosurface").Obj("entry"))
	result := map[uint64]tableAddress{}
	for _, p := range points {
		m, err := kc.member(p.Str("member"))
		if err != nil {
			return nil, err
		}
		address, err := parseAddress(p.Get("address"))
		if err != nil {
			return nil, &bindError{err.Error()}
		}
		offset, err := m.fileoff(address, 1)
		if err != nil {
			return nil, err
		}
		result[address] = tableAddress{p.Str("member"), p.Str("segment"), offset}
	}
	for _, name := range []string{kernelMember, table.Obj("iosurface").Str("member")} {
		m, err := kc.member(name)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(m.segments, func(s segment) bool { return s.address <= m.address && m.address-s.address < s.size })
		if i < 0 {
			return nil, refuse("%s: its header is in none of its segments", name)
		}
		offset, err := m.fileoff(m.address, 1)
		if err != nil {
			return nil, err
		}
		result[m.address] = tableAddress{name, m.segments[i].name, offset}
	}
	return result, nil
}
