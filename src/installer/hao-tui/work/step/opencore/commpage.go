package opencore

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// IntelCommpage.kext is compiled against one kernel and reads every address that moves with a collection's layout from
// a table in its own binary (__DATA,__ic_table). This file has the checks of the kernel's code that the kext relies on,
// the lines of commpage_abi.hpp as the kext's build writes them, and the table (src/kernel/foundation/commpage_build.py
// and kcbind.py).

// userTrapPrologue is user_trap's frame setup (whole instructions, at least 14 bytes), after checking that this kernel's
// user_trap reads the saved state at the offsets IntelCommpage uses.
func userTrapPrologue(code []byte) ([]byte, error) {
	for _, access := range []struct {
		name    string
		pattern []byte
	}{{"flavor 15", []byte{0x41, 0x83, 0x3c, 0x24, 0x0f}}, {"isf at 0xa0", []byte{0x49, 0x8d, 0x84, 0x24, 0xa0, 0, 0, 0}},
		{"err at 0xb0", []byte{0x41, 0x8b, 0x9c, 0x24, 0xb0, 0, 0, 0}}, {"rip at 0xb8", []byte{0x49, 0x8b, 0x8c, 0x24, 0xb8, 0, 0, 0}}} {
		if !bytes.Contains(code, access.pattern) {
			return nil, fmt.Errorf("user_trap: saved-state access (%s) not found", access.name)
		}
	}
	steps := [][]byte{{0x55}, {0x48, 0x89, 0xe5}, {0x41, 0x57}, {0x41, 0x56}, {0x41, 0x55}, {0x41, 0x54}, {0x53}}
	pos := 0
	for pos < 14 {
		step := 0
		for _, s := range steps {
			if bytes.HasPrefix(code[min(pos, len(code)):], s) {
				step = len(s)
				break
			}
		}
		if step == 0 && bytes.HasPrefix(code[min(pos, len(code)):], []byte{0x48, 0x83, 0xec}) {
			step = 4
		}
		if step == 0 {
			return nil, fmt.Errorf("user_trap prologue byte %d is not a known frame-setup instruction", pos)
		}
		pos += step
	}
	return code[:min(pos, len(code))], nil
}

var csrGet = regexp.MustCompile(`(?s)^\x55\x48\x89\xe5\x48\x8b\x0d(....)\x31\xc0\xf6\x41\x06\x08\x74.\xb8\xff\x1f\x00\x00\x23\x81(....)`)

// csrLayout reads, from csr_get_active_config's own code at ADDRESS, where bootArgs is in PE_state and where
// csrActiveConfig is in bootArgs. Another shape is refused: a wrong offset would write into the kernel.
func csrLayout(code []byte, address, peState uint64) (uint64, uint64, error) {
	// the pattern is bytes, not text
	m := csrGet.FindSubmatch(latin1(code))
	if m == nil {
		return 0, 0, errors.New("csr_get_active_config differs from the expected shape")
	}
	first, second := unlatin1(m[1]), unlatin1(m[2])
	bootargs := int64(address) + 11 + int64(int32(binary.LittleEndian.Uint32(first))) - int64(peState)
	csr := int64(binary.LittleEndian.Uint32(second))
	if bootargs < 0 || bootargs >= 0x1000 || csr <= 0 || csr >= 0x1000 {
		return 0, 0, errors.New("csr_get_active_config offsets out of range")
	}
	return uint64(bootargs), uint64(csr), nil
}

// latin1 writes each byte as the character with its number, so that a pattern over bytes matches; unlatin1 undoes it.
func latin1(b []byte) []byte {
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, string(rune(c))...)
	}
	return out
}

func unlatin1(b []byte) []byte {
	var out []byte
	for _, r := range string(b) {
		out = append(out, byte(r))
	}
	return out
}

func decimals(b []byte) string {
	parts := make([]string, len(b))
	for i, v := range b {
		parts[i] = strconv.Itoa(int(v))
	}
	return strings.Join(parts, ",")
}

type abiLine struct{ name, line string }

// abiLines is the collection-dependent definitions of commpage_abi.hpp for TABLE, worded as the kext's build writes
// them, in its order.
func abiLines(table *pyjson.Object) ([]abiLine, error) {
	address := func(point *pyjson.Object) (uint64, error) { return parseAddress(point.Get("address")) }
	fromHex := func(o *pyjson.Object, key string) ([]byte, error) { return hex.DecodeString(o.Str(key)) }
	var lines []abiLine
	add := func(name, line string) { lines = append(lines, abiLine{name, line}) }
	var failed error
	note := func(err error) {
		if err != nil && failed == nil {
			failed = err
		}
	}
	for _, n := range table.List("required") {
		name, _ := n.(string)
		a, err := address(table.Obj("symbols").Obj(name))
		note(err)
		add("addr"+name, fmt.Sprintf("static constexpr uintptr_t addr%s = %#xULL;", name, a))
	}
	io := table.Obj("iosurface")
	add("addr_iosurface_header", "static constexpr uintptr_t addr_iosurface_header = "+io.Str("header")+"ULL;")
	add("addr_iosurface_set_value", "static constexpr uintptr_t addr_iosurface_set_value = "+io.Obj("entry").Str("address")+"ULL;")
	uuid, err := fromHex(io, "uuid")
	note(err)
	add("iosurface_uuid", "static const unsigned char iosurface_uuid[] = {"+decimals(uuid)+"};")
	prefix, err := fromHex(io, "prefix")
	note(err)
	add("iosurface_prefix", "static const unsigned char iosurface_prefix[] = {"+decimals(prefix)+"};")
	trap, err := fromHex(table.Obj("user_trap"), "bytes")
	note(err)
	prologue, err := userTrapPrologue(trap)
	if err != nil {
		return nil, err
	}
	add("user_trap_prefix_length", fmt.Sprintf("static constexpr unsigned user_trap_prefix_length = %d;", len(prologue)))
	add("user_trap_prefix", "static const unsigned char user_trap_prefix[] = {"+decimals(prologue)+"};")
	csr := table.Obj("csr_get_active_config")
	code, err := fromHex(csr, "bytes")
	note(err)
	at, err := address(csr)
	note(err)
	peState, err := address(table.Obj("symbols").Obj("_PE_state"))
	note(err)
	if failed != nil {
		return nil, failed
	}
	bootargs, csrOffset, err := csrLayout(code, at, peState)
	if err != nil {
		return nil, err
	}
	add("pe_state_bootargs_offset", fmt.Sprintf("static constexpr uintptr_t pe_state_bootargs_offset = %#x;", bootargs))
	add("boot_args_csr_offset", fmt.Sprintf("static constexpr uintptr_t boot_args_csr_offset = %#x;", csrOffset))
	add("addr_kernel_header", "static constexpr uintptr_t addr_kernel_header = "+table.Obj("kernel").Str("header")+"ULL;")
	list := func(key string) (string, error) {
		var parts []string
		for _, p := range table.List(key) {
			a, err := address(p.(*pyjson.Object))
			if err != nil {
				return "", err
			}
			parts = append(parts, fmt.Sprintf("%#xULL", a))
		}
		return strings.Join(parts, ","), nil
	}
	for _, key := range []string{"alias_slots", "map_slots"} {
		text, err := list(key)
		note(err)
		add(key, "static const uintptr_t "+key+"[] = {"+text+"};")
	}
	kernelUUID, err := fromHex(table.Obj("kernel"), "uuid")
	note(err)
	add("target_uuid", "static const unsigned char target_uuid[] = {"+decimals(kernelUUID)+"};")
	sites, err := list("hooks")
	note(err)
	add("hook_sites", "static const uintptr_t hook_sites[] = {"+sites+"};")
	var originals []string
	for _, h := range table.List("hooks") {
		raw, err := fromHex(h.(*pyjson.Object), "original")
		note(err)
		originals = append(originals, "{"+decimals(raw)+"}")
	}
	add("hook_original", "static const unsigned char hook_original[][14] = {"+strings.Join(originals, ",")+"};")
	return lines, failed
}

var definition = regexp.MustCompile(`^static (?:constexpr |const )\S+ (?:\S+ )?([A-Za-z_][A-Za-z0-9_]*)(?:\[\])*`)

// headerDefinitions is each definition of a commpage_abi.hpp by its name.
func headerDefinitions(text string) map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if m := definition.FindStringSubmatch(line); m != nil {
			result[m[1]] = line
		}
	}
	return result
}

// codeLines are the lines that are no table entries: facts of this kernel's and IOSurface's code, compiled into
// IntelCommpage. A collection the binder binds must still give these lines exactly.
var codeLines = []string{"iosurface_uuid", "iosurface_prefix", "user_trap_prefix_length", "user_trap_prefix",
	"pe_state_bootargs_offset", "boot_args_csr_offset", "target_uuid"}

const (
	tableMagic   = 0x42544349 // 'ICTB'
	tableVersion = 1
	tableHeader  = 4 + 4 + 4 + 4 + 16 + 16 + 8 + 8 + 8
	hookBytes    = 14
)

// tableLayout says which address sits in which slot of the table: the names, in table order.
type tableLayout struct {
	AliasSlots []string `json:"alias_slots"`
	Hooks      []string `json:"hooks"`
	MapSlots   []string `json:"map_slots"`
	Symbols    []string `json:"symbols"`
	Version    int      `json:"version"`
}

func layoutOf(recipe *binderRecipe) (tableLayout, error) {
	spec := recipe.binder.Obj("commpage")
	names := func(key string) []string {
		out := []string{}
		for _, v := range spec.List(key) {
			s, _ := v.(string)
			out = append(out, s)
		}
		return out
	}
	l := tableLayout{Symbols: names("required"), AliasSlots: names("alias_slots"), MapSlots: names("map_slots"), Hooks: []string{}, Version: tableVersion}
	for _, h := range spec.List("hooks") {
		l.Hooks = append(l.Hooks, h.(*pyjson.Object).Str("name"))
	}
	for _, group := range [][]string{l.Symbols, l.AliasSlots, l.MapSlots, l.Hooks} {
		if len(group) == 0 || len(group) >= 256 {
			return l, errors.New("IntelCommpage table slot counts out of range")
		}
		for _, name := range group {
			if strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r > 0x7e || r == '"' || r == '\\' }) {
				return l, fmt.Errorf("IntelCommpage table slot name %q is not plain", name)
			}
		}
	}
	return l, nil
}

func (l tableLayout) counts() []byte {
	return []byte{byte(len(l.Symbols)), byte(len(l.AliasSlots)), byte(len(l.MapSlots)), byte(len(l.Hooks))}
}

// id is the first 16 bytes of the sha256 of the layout as compact JSON with sorted keys: the names are plain, so this
// is what Python writes.
func (l tableLayout) id() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(l)
	sum := sha256.Sum256(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	return sum[:16]
}

func (l tableLayout) size() int {
	n := len(l.Symbols) + len(l.AliasSlots) + len(l.MapSlots) + len(l.Hooks)
	return (tableHeader + 8*n + hookBytes*len(l.Hooks) + 7) / 8 * 8
}

// tableValues is what the table holds.
type tableValues struct {
	kernelUUID                                  []byte
	kernelHeader, iosurfaceHeader, iosurfaceSet uint64
	symbols, aliasSlots, mapSlots, hookSites    []uint64
	hookOriginal                                [][]byte
}

// valuesOf takes the table's values from commpageTable's result.
func valuesOf(table *pyjson.Object) (tableValues, error) {
	var v tableValues
	var failed error
	address := func(x any) uint64 {
		a, err := parseAddress(x)
		if err != nil && failed == nil {
			failed = err
		}
		return a
	}
	points := func(key string) []uint64 {
		out := []uint64{}
		for _, p := range table.List(key) {
			out = append(out, address(p.(*pyjson.Object).Get("address")))
		}
		return out
	}
	var err error
	if v.kernelUUID, err = hex.DecodeString(table.Obj("kernel").Str("uuid")); err != nil {
		return v, err
	}
	v.kernelHeader = address(table.Obj("kernel").Get("header"))
	v.iosurfaceHeader = address(table.Obj("iosurface").Get("header"))
	v.iosurfaceSet = address(table.Obj("iosurface").Obj("entry").Get("address"))
	for _, n := range table.List("required") {
		name, _ := n.(string)
		v.symbols = append(v.symbols, address(table.Obj("symbols").Obj(name).Get("address")))
	}
	v.aliasSlots, v.mapSlots, v.hookSites = points("alias_slots"), points("map_slots"), points("hooks")
	for _, h := range table.List("hooks") {
		raw, err := hex.DecodeString(h.(*pyjson.Object).Str("original"))
		if err != nil {
			return v, err
		}
		v.hookOriginal = append(v.hookOriginal, raw)
	}
	return v, failed
}

// tableBytes is the contents of __DATA,__ic_table for VALUES.
func tableBytes(l tableLayout, v tableValues) ([]byte, error) {
	if len(v.symbols) != len(l.Symbols) || len(v.aliasSlots) != len(l.AliasSlots) || len(v.mapSlots) != len(l.MapSlots) ||
		len(v.hookSites) != len(l.Hooks) || len(v.hookOriginal) != len(l.Hooks) {
		return nil, errors.New("IntelCommpage table values do not fill its layout")
	}
	if len(v.kernelUUID) != 16 {
		return nil, errors.New("IntelCommpage table UUID or hook bytes have the wrong length")
	}
	le := binary.LittleEndian
	data := le.AppendUint32(nil, tableMagic)
	data = le.AppendUint32(data, tableVersion)
	data = le.AppendUint32(data, uint32(l.size()))
	data = append(append(append(data, l.counts()...), l.id()...), v.kernelUUID...)
	for _, group := range [][]uint64{{v.kernelHeader, v.iosurfaceHeader, v.iosurfaceSet}, v.symbols, v.aliasSlots, v.mapSlots, v.hookSites} {
		for _, word := range group {
			data = le.AppendUint64(data, word)
		}
	}
	for _, h := range v.hookOriginal {
		if len(h) != hookBytes {
			return nil, errors.New("IntelCommpage table UUID or hook bytes have the wrong length")
		}
		data = append(data, h...)
	}
	return append(data, make([]byte, l.size()-len(data))...), nil
}

// tableKernel checks a table's header against the layout and returns the kernel UUID it was made for.
func tableKernel(data []byte, l tableLayout) ([]byte, error) {
	if len(data) < tableHeader {
		return nil, errors.New("IntelCommpage table: shorter than its header")
	}
	le := binary.LittleEndian
	if magic, version := le.Uint32(data), le.Uint32(data[4:]); magic != tableMagic || version != tableVersion {
		return nil, fmt.Errorf("IntelCommpage table: magic/version %#x/%d, expected %#x/%d", magic, version, tableMagic, tableVersion)
	}
	if int(le.Uint32(data[8:])) != l.size() || len(data) != l.size() || !bytes.Equal(data[12:16], l.counts()) || !bytes.Equal(data[16:32], l.id()) {
		return nil, errors.New("IntelCommpage table: size, slot counts or layout differ from this binder recipe")
	}
	return data[32:48], nil
}

// findTable is where __DATA,__ic_table is in a thin x86_64 kext binary; found is false for a kext from before the table.
func findTable(binary []byte) (offset, size int, found bool, err error) {
	cmds, err := loadCommands(binary, 0, true)
	if err != nil {
		return 0, 0, false, errors.New("Expected thin Intel Mach-O")
	}
	count := 0
	for _, c := range cmds {
		if c.cmd != lcSegment64 || c.size < 72 {
			continue
		}
		sections, _ := u32(binary, c.pos+64)
		for i := range int(sections) {
			s := c.pos + 72 + 80*i
			if s+80 > c.pos+c.size {
				return 0, 0, false, errors.New("kext sections exceed their segment command")
			}
			if cstring(binary[s+16:s+32]) == "__DATA" && cstring(binary[s:s+16]) == "__ic_table" {
				length, _ := u64(binary, s+40)
				at, _ := u32(binary, s+48)
				if !within(uint64(at), length, len(binary)) {
					return 0, 0, false, errors.New("the IntelCommpage table is not inside the kext binary")
				}
				offset, size, count = int(at), int(length), count+1
			}
		}
	}
	if count > 1 {
		return 0, 0, false, errors.New("kext has more than one IntelCommpage table")
	}
	return offset, size, count == 1, nil
}

// stampTable is BINARY with its table replaced by TABLE. The kext's own table must already be this layout and version,
// for the same kernel.
func stampTable(binary []byte, l tableLayout, table []byte) ([]byte, error) {
	offset, size, found, err := findTable(binary)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("kext has no IntelCommpage table (__DATA,__ic_table)")
	}
	current, err := tableKernel(binary[offset:offset+size], l)
	if err != nil {
		return nil, err
	}
	next, err := tableKernel(table, l)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(current, next) {
		return nil, fmt.Errorf("IntelCommpage was compiled for kernel %x, the table is for %x", current, next)
	}
	return append(append(bytes.Clone(binary[:offset]), table...), binary[offset+size:]...), nil
}
