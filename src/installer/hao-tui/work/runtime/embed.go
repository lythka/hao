package runtime

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// The stub maker of hao-embed, as hao-runtime-on-mac uses it: `--stubs OUT --root ROOT --skeletons DIR --list LIST`.
// A stub is the x86_64 slice the kernel runs for an arm64-only program: the release's skeleton of it (the stub as
// the linker left it, with the program's bytes zeroed) filled from the program, given the program's load-time
// identity, and signed ad hoc with the program's identifier and entitlements. Not here, because the installer never
// runs them: linking a stub (it needs a compiler), --in-place, -o, --host-test, --translate, --self-contained,
// --arm-app-member, --scan and --save-skeletons.

var le, be = binary.LittleEndian, binary.BigEndian

const (
	lcBuildVersion    = 0x32
	lcVersionMinMacOS = 0x24
	lcSourceVersion   = 0x2A
	lcRpath           = 0x8000001C
	lcDyldEnvironment = 0x27
	lcLoadDylinker    = 0xE
	lcMain            = 0x80000028
	mhExecute         = 2
	libSystem         = "/usr/lib/libSystem.B.dylib"
	signatureRoom     = 16 // codesign adds LC_CODE_SIGNATURE in the header padding
	haoLibDir         = "/usr/lib/hao"
	execSandbox       = "com.apple.private.sandbox.profile"
)

var (
	// What native code reads from the main executable by section name: these __TEXT sections, and every section of
	// a segment the toolchain does not make.
	carry             = []string{"__info_plist", "__config", "__launchd", "__launchctl", "__xpcproxy", "__launchd_plist"}
	toolchainSegments = []string{"__PAGEZERO", "__TEXT", "__DATA", "__DATA_CONST", "__DATA_DIRTY", "__AUTH", "__AUTH_CONST",
		"__LINKEDIT", "__OBJC", "__IMPORT", "__TEXT_EXEC", "__TPRO_CONST"}
	objcLibs = []string{"/usr/lib/libobjc.A.dylib", "/System/Library/Frameworks/CoreFoundation.framework",
		"/System/Library/Frameworks/Foundation.framework"}
	haoLibs       = []string{"@rpath/libhao.dylib", "@rpath/libhao_identity.dylib"}
	platformNames = map[uint32]string{1: "macos", 2: "ios", 3: "tvos", 4: "watchos", 5: "bridgeos", 6: "maccatalyst",
		7: "iossimulator", 8: "tvossimulator", 9: "watchossimulator", 10: "driverkit", 11: "visionos", 12: "visionossimulator"}
	constraintOptions = map[uint32]string{8: "--launch-constraint-self", 9: "--launch-constraint-parent",
		10: "--launch-constraint-responsible", 11: "--library-constraint"}
)

func sub(b []byte, from, to uint64) []byte {
	n := uint64(len(b))
	from, to = min(from, n), min(to, n)
	if from >= to {
		return nil
	}
	return b[from:to]
}

func u32(b []byte, at int) uint32 {
	var v [4]byte
	copy(v[:], sub(b, uint64(at), uint64(at)+4))
	return le.Uint32(v[:])
}

func u64(b []byte, at int) uint64 {
	var v [8]byte
	copy(v[:], sub(b, uint64(at), uint64(at)+8))
	return le.Uint64(v[:])
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// eligible says why DATA gets no stub slice, or "" if it gets one.
func eligible(data []byte) string {
	sl := codesig.Slices(data)
	if len(sl) == 0 {
		return "not a Mach-O"
	}
	for _, s := range sl {
		if s.CPU == codesig.CPUX8664 {
			return "already has x86_64"
		}
	}
	mo := codesig.ArmSlice(data)
	if mo == nil || len(mo) < 32 || le.Uint32(mo[12:]) != mhExecute {
		return "no arm64 executable slice"
	}
	for c, err := range codesig.LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			break
		}
		if c.Cmd == lcMain {
			return ""
		}
	}
	return "no LC_MAIN (kernel or static image)"
}

// thinFile reads a thin 64-bit Mach-O of the build folder.
func thinFile(path string) ([]byte, error) {
	mo, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if u32(mo, 0) != codesig.Magic64 {
		return nil, fmt.Errorf("%s: not a thin 64-bit Mach-O", path)
	}
	return mo, nil
}

// machoMinos checks that the object at PATH names a deployment target, as the link of a stub needs it.
func machoMinos(path string) error {
	mo, err := thinFile(path)
	if err != nil {
		return err
	}
	for c, err := range codesig.LoadCommands(mo, path, 0) {
		if err != nil {
			return err
		}
		if c.Cmd == lcBuildVersion || c.Cmd == lcVersionMinMacOS {
			return nil
		}
	}
	return fmt.Errorf("%s: no LC_BUILD_VERSION", path)
}

func rpathsOf(mo []byte, what string) ([]string, error) {
	var out []string
	for c, err := range codesig.LoadCommands(mo, what, 0) {
		if err != nil {
			return nil, err
		}
		if c.Cmd == lcRpath {
			o := uint64(u32(mo, c.Off+8))
			out = append(out, decode(codesig.CString(sub(mo, uint64(c.Off)+o, uint64(c.Off+c.Size)))))
		}
	}
	return out, nil
}

type sectionKey struct{ seg, name string }

type section struct {
	data              []byte
	maxprot, initprot uint32
}

// carried is the rule for one section of the arm64 executable slice.
func carried(seg, sect string, initprot, flags uint32) bool {
	if seg == "__TEXT" {
		return slices.Contains(carry, sect)
	}
	t := flags & 0xFF
	return !slices.Contains(toolchainSegments, seg) && initprot&4 == 0 && t != 0x1 && t != 0xC && t != 0x12
}

// carriedSections gives the sections the stub carries from the arm64 executable slice MO.
func carriedSections(mo []byte) (map[sectionKey]section, error) {
	out := map[sectionKey]section{}
	if mo == nil || u32(mo, 12) != mhExecute {
		return out, nil
	}
	for c, err := range codesig.LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return nil, err
		}
		if c.Cmd != 0x19 {
			continue
		}
		off, size := c.Off, c.Size
		seg := decode(codesig.CString(sub(mo, uint64(off+8), uint64(off+24))))
		maxprot, initprot, nsect := u32(mo, off+56), u32(mo, off+60), int(u32(mo, off+64))
		if size < 72 || nsect > (size-72)/80 {
			return nil, fmt.Errorf("%s: sections overrun the command", seg)
		}
		for k := range nsect {
			so := off + 72 + 80*k
			name := decode(codesig.CString(mo[so : so+16]))
			if !carried(seg, name, initprot, u32(mo, so+64)) {
				continue
			}
			ssize, foff := u64(mo, so+40), uint64(u32(mo, so+48))
			if foff+ssize < foff || foff+ssize > uint64(len(mo)) {
				return nil, fmt.Errorf("section %s,%s outside the slice", seg, name)
			}
			out[sectionKey{seg, name}] = section{bytes.Clone(mo[foff : foff+ssize]), maxprot, initprot}
		}
	}
	return out, nil
}

// usesObjC reports whether the arm64 executable slice links libobjc, CoreFoundation or Foundation.
func usesObjC(mo []byte) (bool, error) {
	if mo == nil {
		return true, nil
	}
	for c, err := range codesig.LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return false, err
		}
		switch c.Cmd & 0x7FFFFFFF {
		case 0xC, 0x18, 0x1F, 0x20, 0x23:
			name := codesig.CString(sub(mo, uint64(c.Off)+uint64(u32(mo, c.Off+8)), uint64(c.Off+c.Size)))
			for _, p := range objcLibs {
				if bytes.HasPrefix(name, []byte(p)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

var dylibKinds = map[uint32]string{0xC: "load", 0x80000018: "weak", 0x8000001F: "reexport", 0x20: "lazy", 0x80000023: "upward"}

type dylib struct {
	kind, name      string
	current, compat uint32
}

// dylibCommands lists a thin Mach-O's dylib load commands, in load-command order.
func dylibCommands(mo []byte) ([]dylib, error) {
	var out []dylib
	for c, err := range codesig.LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return nil, err
		}
		kind, ok := dylibKinds[c.Cmd]
		if !ok {
			continue
		}
		if c.Size < 24 {
			return nil, fmt.Errorf("bad dylib command size %d", c.Size)
		}
		name := ""
		if no := int(u32(mo, c.Off+8)); no >= 24 && no < c.Size {
			name = decode(codesig.CString(mo[c.Off+no : c.Off+c.Size]))
		}
		out = append(out, dylib{kind, name, u32(mo, c.Off+16), u32(mo, c.Off+20)})
	}
	return out, nil
}

// buildVersion gives (platform, minos, sdk) of the image MO as dyld and the kernel read it: its one
// LC_BUILD_VERSION, or LC_VERSION_MIN_MACOSX (platform macOS). An error for none, or for more than one (a zippered
// image: the stub would have to choose).
func buildVersion(mo []byte, what string) ([3]uint32, error) {
	var found [][3]uint32
	for c, err := range codesig.LoadCommands(mo, what, 0) {
		if err != nil {
			return [3]uint32{}, err
		}
		switch {
		case c.Cmd == lcBuildVersion && c.Size >= 24:
			found = append(found, [3]uint32{u32(mo, c.Off+8), u32(mo, c.Off+12), u32(mo, c.Off+16)})
		case c.Cmd == lcVersionMinMacOS && c.Size >= 16:
			found = append(found, [3]uint32{1, u32(mo, c.Off+8), u32(mo, c.Off+12)})
		case c.Cmd == 0x25 || c.Cmd == 0x2F || c.Cmd == 0x30:
			return [3]uint32{}, fmt.Errorf("%s: LC_VERSION_MIN for a non-macOS platform (cmd 0x%x)", what, c.Cmd)
		}
	}
	if len(found) != 1 {
		return [3]uint32{}, fmt.Errorf("%s: %d build versions (LC_BUILD_VERSION / LC_VERSION_MIN_MACOSX); the stub carries exactly one", what, len(found))
	}
	return found[0], nil
}

func version(v uint32) string { return fmt.Sprintf("%d.%d.%d", v>>16, v>>8&0xFF, v&0xFF) }

// firstSectionOffset is the lowest file offset of a section with file contents (the end of the header padding).
func firstSectionOffset(mo []byte) (int, error) {
	low := uint64(len(mo))
	for c, err := range codesig.LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return 0, err
		}
		if c.Cmd != 0x19 {
			continue
		}
		for k := range int(u32(mo, c.Off+64)) {
			so := c.Off + 72 + 80*k
			if so >= len(mo) {
				break // nothing more to read: every further section reads as zeros
			}
			foff, ssize, t := uint64(u32(mo, so+48)), u64(mo, so+40), u32(mo, so+64)&0xFF
			if foff != 0 && ssize != 0 && t != 0x1 && t != 0xC && t != 0x12 {
				low = min(low, foff)
			}
		}
	}
	return int(low), nil
}

type rawCmd struct {
	cmd uint32
	b   []byte
}

func rawCommands(mo []byte, what string) ([]rawCmd, error) {
	var out []rawCmd
	for c, err := range codesig.LoadCommands(mo, what, 0) {
		if err != nil {
			return nil, err
		}
		out = append(out, rawCmd{c.Cmd, mo[c.Off : c.Off+c.Size]})
	}
	return out, nil
}

func of(cmds []rawCmd, kind uint32) [][]byte {
	var out [][]byte
	for _, c := range cmds {
		if c.cmd == kind {
			out = append(out, c.b)
		}
	}
	return out
}

func strs(cmds [][]byte) []string {
	out := []string{}
	for _, b := range cmds {
		out = append(out, lcStr(b))
	}
	return out
}

func pyList(s []string) string {
	q := make([]string, len(s))
	for i, x := range s {
		q[i] = "'" + x + "'"
	}
	return "[" + strings.Join(q, ", ") + "]"
}

var errShortCommand = errors.New("a load command is too short for the field the stub takes from it")

// applyIdentity gives the unsigned stub MO the arm slice ARM's load-time identity by the rules: the copied commands
// (LC_BUILD_VERSION whole, with its tools; LC_SOURCE_VERSION; the LC_RPATHs, after the stub's own OWNRPATHS;
// LC_DYLD_ENVIRONMENT) and the derived fields (LC_MAIN stacksize, the MH flags the kernel reads, libSystem's link
// versions; an LC_VERSION_MIN_MACOSX's minos and sdk in the stub's LC_BUILD_VERSION). The load commands are
// rewritten in the header padding; the file's other bytes do not move. libhao and libhao_identity are named by
// their installed paths, so dyld loads them from there and searches no rpath for them.
func applyIdentity(mo, arm []byte, ownRpaths []string) ([]byte, error) {
	mo = bytes.Clone(mo)
	stubCmds, err := rawCommands(mo, "the stub")
	if err != nil {
		return nil, err
	}
	armCmds, err := rawCommands(arm, "Mach-O")
	if err != nil {
		return nil, err
	}
	if !slices.Equal(strs(of(armCmds, lcLoadDylinker)), strs(of(stubCmds, lcLoadDylinker))) {
		return nil, errors.New("the arm slice's LC_LOAD_DYLINKER is not the stub's")
	}
	armBV, armSrc, armMain := of(armCmds, lcBuildVersion), of(armCmds, lcSourceVersion), of(armCmds, lcMain)
	stubRpaths := strs(of(stubCmds, lcRpath))
	if !slices.Equal(stubRpaths, ownRpaths) {
		return nil, fmt.Errorf("the relinked stub's rpaths %s are not hao-stub's %s", pyList(stubRpaths), pyList(ownRpaths))
	}
	var extra [][]byte
	for _, b := range of(armCmds, lcRpath) {
		if !slices.Contains(stubRpaths, lcStr(b)) {
			extra = append(extra, b)
		}
	}
	extra = append(extra, of(armCmds, lcDyldEnvironment)...)
	deps, err := dylibCommands(arm)
	if err != nil {
		return nil, err
	}
	var armLibSystem *dylib
	for i, d := range deps {
		if d.name == libSystem {
			armLibSystem = &deps[i]
			break
		}
	}
	lastRpath := -1
	for k, c := range stubCmds {
		if c.cmd == lcRpath {
			lastRpath = k
		}
	}
	var out [][]byte
	inserted := false
	for k, c := range stubCmds {
		b := c.b
		isLoad := c.cmd == 0xC || c.cmd == 0x80000018
		switch {
		case c.cmd == lcBuildVersion:
			if len(armBV) != 0 {
				b = armBV[0]
			} else {
				bv, err := buildVersion(arm, "arm slice")
				if err != nil {
					return nil, err
				}
				if len(b) < 20 {
					return nil, errShortCommand
				}
				b = bytes.Clone(b)
				le.PutUint32(b[8:], bv[0])
				le.PutUint32(b[12:], bv[1])
				le.PutUint32(b[16:], bv[2])
			}
		case c.cmd == lcSourceVersion:
			if len(armSrc) == 0 {
				continue
			}
			b = armSrc[0]
		case c.cmd == lcMain && len(armMain) != 0:
			if len(b) < 24 || len(armMain[0]) < 24 {
				return nil, errShortCommand
			}
			b = bytes.Clone(b)
			copy(b[16:24], armMain[0][16:24])
		case isLoad && slices.Contains(haoLibs, lcStr(b)):
			if len(b) < 24 {
				return nil, errShortCommand
			}
			s := lcStr(b)
			name := append([]byte(haoLibDir+"/"+s[strings.LastIndex(s, "/")+1:]), 0)
			name = append(name, make([]byte, -(24+len(name))&7)...)
			nb := make([]byte, 24, 24+len(name))
			le.PutUint32(nb, c.cmd)
			le.PutUint32(nb[4:], uint32(24+len(name)))
			le.PutUint32(nb[8:], 24)
			copy(nb[12:24], b[12:24])
			b = append(nb, name...)
		case isLoad && armLibSystem != nil && lcStr(b) == libSystem:
			if len(b) < 24 {
				return nil, errShortCommand
			}
			b = bytes.Clone(b)
			le.PutUint32(b[16:], armLibSystem.current)
			le.PutUint32(b[20:], armLibSystem.compat)
		}
		out = append(out, b)
		if k == lastRpath {
			out = append(out, extra...)
			inserted = true
		}
	}
	if !inserted {
		out = append(out, extra...)
	}
	if len(armSrc) != 0 && len(of(stubCmds, lcSourceVersion)) == 0 {
		out = append(out, armSrc...)
	}
	blob := bytes.Join(out, nil)
	first, err := firstSectionOffset(mo)
	if err != nil {
		return nil, err
	}
	if 32+len(blob)+signatureRoom > first {
		return nil, fmt.Errorf("no room for the program's load commands (%d bytes) in the stub's header", len(blob))
	}
	old := int(le.Uint32(mo[20:]))
	clear(mo[32 : 32+max(old, len(blob))])
	copy(mo[32:], blob)
	le.PutUint32(mo[16:], uint32(len(out)))
	le.PutUint32(mo[20:], uint32(len(blob)))
	flags := le.Uint32(mo[24:])&^mhPolicyFlags | le.Uint32(arm[24:])&mhPolicyFlags
	le.PutUint32(mo[24:], flags)
	return mo, nil
}

// pagezeroCheck refuses an arm slice without __PAGEZERO (the kernel reserves it; the stub's is the program's).
func pagezeroCheck(mo []byte) error {
	for c, err := range codesig.LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return err
		}
		if c.Cmd == 0x19 && string(codesig.CString(sub(mo, uint64(c.Off+8), uint64(c.Off+24)))) == "__PAGEZERO" {
			return nil
		}
	}
	return errors.New("the arm slice has no __PAGEZERO")
}

// fillSkeleton gives the skeleton KEY of the folder DIR with the program's carried SECTIONS in their places: the
// stub as the linker made it.
func fillSkeleton(dir string, sections map[sectionKey]section, key string) ([]byte, error) {
	p := filepath.Join(dir, key+".skel")
	if !isFile(p) {
		return nil, errors.New("no skeleton " + key)
	}
	mo, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	text, err := os.ReadFile(filepath.Join(dir, key+".json"))
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(text)
	if err != nil {
		return nil, err
	}
	bad := fmt.Errorf("skeleton %s: its list of sections is malformed", key)
	o, _ := v.(pyjson.Object)
	list, _ := o.Get("sections")
	meta, ok := list.([]any)
	if !ok {
		return nil, bad
	}
	type place struct {
		key       sectionKey
		off, size uint64
	}
	var places []place
	names := map[sectionKey]bool{}
	for _, m := range meta {
		f, _ := m.([]any)
		if len(f) != 4 {
			return nil, bad
		}
		seg, ok1 := f[0].(string)
		name, ok2 := f[1].(string)
		off, err1 := number(f[2])
		size, err2 := number(f[3])
		if !ok1 || !ok2 || err1 != nil || err2 != nil {
			return nil, bad
		}
		places = append(places, place{sectionKey{seg, name}, off, size})
		names[sectionKey{seg, name}] = true
	}
	same := len(names) == len(sections)
	for k := range sections {
		same = same && names[k]
	}
	if !same {
		return nil, fmt.Errorf("skeleton %s: its sections are not this program's", key)
	}
	for _, pl := range places {
		blob := sections[pl.key].data
		if uint64(len(blob)) != pl.size || pl.off+pl.size < pl.off || pl.off+pl.size > uint64(len(mo)) || bytes.ContainsFunc(mo[pl.off:pl.off+pl.size], func(r rune) bool { return r != 0 }) {
			return nil, fmt.Errorf("skeleton %s: section %s,%s does not fit", key, pl.key.seg, pl.key.name)
		}
		copy(mo[pl.off:], blob)
	}
	return mo, nil
}

func number(v any) (uint64, error) {
	n, ok := v.(interface{ Int64() (int64, error) })
	if !ok {
		return 0, errors.New("not a number")
	}
	i, err := n.Int64()
	if err != nil || i < 0 {
		return 0, errors.New("not a size")
	}
	return uint64(i), nil
}

// sliceRecord is the stub's __TEXT,__hao_slice for the arm slice ARM (include/hao/macho.h hao_slice_record): magic,
// version 1, the CodeDirectory's hash type, two zero bytes and its cdhash. The stub's signature does not cover the
// arm slice, so every stub names the slice it was made for; a program whose arm slice is unsigned or does not
// verify is refused.
func sliceRecord(arm []byte) ([]byte, *codesig.Signature, error) {
	c, err := codesig.Check(arm)
	if err != nil {
		return nil, nil, fmt.Errorf("the arm slice's load commands: %w", err)
	}
	if c.Verdict == "unsigned" {
		return nil, nil, errors.New("the arm slice is not code signed (hao runs an embedded program only from signed code)")
	}
	if c.Verdict != "valid" {
		return nil, nil, fmt.Errorf("the arm slice's code signature is not valid (%s)", c.Why)
	}
	return slices.Concat([]byte("haoslice"), []byte{1, c.HashType, 0, 0}, c.CDHash), c.Signature, nil
}

// bundleContents gives the Contents folder of the bundle whose Contents/MacOS holds PATH, else "".
func bundleContents(path string) string {
	d := filepath.Dir(realpath(path))
	if filepath.Base(d) == "MacOS" && filepath.Base(filepath.Dir(d)) == "Contents" {
		return filepath.Dir(d)
	}
	return ""
}

type bound struct {
	slot   uint32
	source string // the bundle's file, or "__TEXT,__info_plist"; "" where the arm slice binds nothing
	data   []byte
}

var boundSlots = []struct {
	slot uint32
	name string
}{{codesig.SlotInfo, "Info.plist"}, {codesig.SlotResources, "_CodeSignature/CodeResources"}}

const infoSection = "__TEXT,__info_plist"

// boundData gives, for special slots -1 (Info.plist) and -3 (resource seal), what the arm slice's signature binds:
// the bundle file whose bytes have the arm slice's slot hash, or for slot -1 the carried __TEXT,__info_plist
// section of a tool. An error if the arm slice binds data that neither matches (the bundle on disk differs from its
// signature).
func boundData(path string, arm []byte, sections map[sectionKey]section) ([]bound, error) {
	contents := bundleContents(path)
	info, haveInfo := sections[sectionKey{"__TEXT", "__info_plist"}]
	var out []bound
	for _, s := range boundSlots {
		want, err := codesig.SpecialSlots(arm, s.slot)
		if err != nil {
			return nil, err
		}
		if len(want) == 0 {
			out = append(out, bound{slot: s.slot})
			continue
		}
		var cands []bound
		if f := filepath.Join(contents, s.name); contents != "" && isFile(f) {
			data, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			cands = append(cands, bound{s.slot, f, data})
		}
		if s.slot == codesig.SlotInfo && haveInfo {
			cands = append(cands, bound{s.slot, infoSection, info.data})
		}
		found := false
	next:
		for _, c := range cands {
			for t, h := range want {
				if d, err := codesig.Digest(t, c.data); err != nil || !bytes.Equal(d, h) {
					continue next
				}
			}
			if c.data == nil {
				c.data = []byte{}
			}
			out, found = append(out, c), true
			break
		}
		if !found {
			msg := "is not found"
			if len(cands) != 0 {
				var names []string
				for _, c := range cands {
					names = append(names, c.source)
				}
				msg = strings.Join(names, ", ") + " does not match"
			}
			return nil, fmt.Errorf("signature binds a %s (slot -%d) that %s", s.name, s.slot, msg)
		}
	}
	return out, nil
}

// pin is what a dropped-constraints line names: the slot's name, the arm slice's cdhash, the constraint blob's
// sha256.
type pin struct{ slot, cdhash, sha256 string }

const lowerHex = "0123456789abcdef"

// readDropped reads the constraints that may be left out, by program path: one per line, "PATH SLOT CDHASH SHA256"
// (# comments). A line names exactly one blob of one build of one program; nothing else may be left out.
func readDropped(name string, text []byte) (map[string]map[pin]bool, error) {
	out := map[string]map[pin]bool{}
	lines := strings.SplitAfter(string(text), "\n")
	for n, line := range lines {
		line, _, _ = strings.Cut(line, "#")
		w := strings.Fields(line)
		if len(w) == 0 {
			continue
		}
		known := false
		if len(w) == 4 {
			for _, s := range codesig.ConstraintSlots {
				known = known || s == w[1]
			}
		}
		if !known || len(w[2]) != 40 || len(w[3]) != 64 || strings.Trim(w[2]+w[3], lowerHex) != "" {
			return nil, fmt.Errorf("%s:%d: not PATH SLOT CDHASH SHA256", name, n+1)
		}
		if out[w[0]] == nil {
			out[w[0]] = map[pin]bool{}
		}
		out[w[0]][pin{w[1], w[2], w[3]}] = true
	}
	return out, nil
}
