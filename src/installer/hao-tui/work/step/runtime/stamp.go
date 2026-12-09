package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// HaoExec's stamp (the payload's stamp_identity.py): the identity of one kernel, read from a
// BootKernelExtensions.kc (the com.apple.kernel fileset entry: LC_UUID, its symbols, the activator table, the
// addresses of the kernel functions the kext calls, and the exec fd's private callees and structure offsets from
// exec_shell_imgact's code), written into the kext's __DATA,__hao_identity section. The kext checks all of it again
// at load and stays inactive on any mismatch, so a kext stamped for another kernel does nothing.

const (
	stampMagic, stampVersion = 0x494F4148, 3 // "HAOI"
	stampSize                = 8 + 16 + 15*8 + 8*4
	lcFilesetEntry           = 0x80000035
)

var (
	slideChecks = []string{"_IOSleep", "_ml_set_interrupts_enabled", "_sysctl_register_oid"}
	// Exported functions the exec fd template's calls must reach.
	fdExports = []string{"_vfs_context_proc", "_falloc_withinit", "_vnode_ref_ext", "_vnops", "_lck_mtx_lock", "_lck_mtx_unlock"}
	fdCalls   = []string{"_VNOP_OPEN", "_VNOP_CLOSE"} // called by HaoExec through the stamp
	want      = append([]string{"_printf", "_image_activation_callbacks"}, slideChecks...)
)

// The exec fd: HaoExec gives a routed process a read-only descriptor of the program the kernel ran. The steps are
// those of exec_shell_imgact's own setuid-script descriptor, in this kernel's code, matched byte for byte: a call
// that lands on an exported symbol must land on the one named; the private callees must begin with a frame prologue
// inside the kernel's text. Anything else, and the fd stays off (zeros): routing is unchanged.
var fdTemplate = []string{
	"49 8b bc 24 {ctx:i32}", // mov rdi, [imgp + ip_vfs_context]
	"e8 {_vfs_context_proc:r32}", "48 89 c3",
	"49 8b 94 24 {ctx2:i32}", "48 8b 72 08", // ctx again; its ucred
	"48 c7 04 24 00 00 00 00", "48 8d 4d *", "4c 8d 45 *", "48 89 c7 45 31 c9",
	"e8 {_falloc_withinit:r32}", "85 c0 0f 85 * * * *",
	"49 8b 7c 24 {ip_vp:i8}", "31 f6 31 d2", "e8 {_vnode_ref_ext:r32}",
	"85 c0 74 *", "8b 75 * 48 8b 55 * 48 89 df", "e8 {fp_free:r32}", "b8 02 00 00 00 e9 * * * *",
	"4c 8b 75 *", "49 8b 46 {fp_glob:i8}", // fp->fp_glob
	"c7 40 {fg_flag:i8} 01 00 00 00", // fg_flag = FREAD
	"48 8d 0d {_vnops:r32}", "48 89 48 {fg_ops:i8}",
	"4d 89 e5", "49 8b 4c 24 {ip_vp2:i8}", "48 89 48 {fg_data:i8}",
	"49 89 df", "49 81 c7 {fd_lock:i32}", "4c 89 ff", "e8 {_lck_mtx_lock:r32}",
	"44 8b 65 *", "48 89 df 44 89 e6 31 d2", "e8 {procfdtbl_releasefd:r32}",
	"48 89 df 44 89 e6 4c 89 f2 b9 01 00 00 00", "e8 {fp_drop:r32}",
	"4c 89 ff", "e8 {_lck_mtx_unlock:r32}",
}

type token struct {
	kind string // "b" a byte, "*" any byte, "i8", "i32", "r32" a capture
	name string
	b    byte
}

func template() []token {
	var out []token
	for _, part := range fdTemplate {
		for _, tok := range strings.Fields(part) {
			switch {
			case tok == "*":
				out = append(out, token{kind: "*"})
			case strings.HasPrefix(tok, "{"):
				name, kind, _ := strings.Cut(tok[1:len(tok)-1], ":")
				out = append(out, token{kind: kind, name: name})
			default:
				var b byte
				fmt.Sscanf(tok, "%02x", &b)
				out = append(out, token{kind: "b", b: b})
			}
		}
	}
	return out
}

// match matches the template at AT in CODE (which begins at the address BASE); nil if it does not match.
func match(code []byte, at int, base uint64, tmpl []token) map[string]uint64 {
	got, i := map[string]uint64{}, at
	for _, t := range tmpl {
		switch t.kind {
		case "b":
			if i >= len(code) || code[i] != t.b {
				return nil
			}
			i++
		case "*":
			i++
		case "i8":
			if i >= len(code) {
				return nil
			}
			got[t.name] = uint64(code[i])
			i++
		case "i32":
			if i+4 > len(code) {
				return nil
			}
			got[t.name] = uint64(le.u32(code, i))
			i += 4
		default: // r32: relative to the end of the displacement
			if i+4 > len(code) {
				return nil
			}
			got[t.name] = base + uint64(i) + 4 + uint64(int64(int32(le.u32(code, i))))
			i += 4
		}
		if i > len(code) {
			return nil
		}
	}
	return got
}

// Identity is what HaoExec needs of one kernel.
type Identity struct {
	UUID    [16]byte
	Header  uint64
	Printf  uint64
	Table   uint64
	Acts    [3]uint64
	Checks  [3]uint64
	FD      [14]uint64 // all zero when the kernel's own setuid-script descriptor code is not found
	FDOff   string     // why the exec fd is off, or ""
	shownFD bool
}

type kseg struct{ vm, vs, fo, fs uint64 }

// KernelIdentity reads the identity from the bytes of a kernel collection.
func KernelIdentity(kc []byte) (*Identity, error) {
	var headerVM, hoff uint64
	found := false
	for c, err := range codesig.LoadCommands(kc, "Mach-O at 0x0", 0) {
		if err != nil {
			return nil, malformedInput(err)
		}
		if c.Cmd == lcFilesetEntry && c.Size >= 32 {
			stroff := uint64(le.u32(kc, c.Off+24))
			if string(codesig.CString(cut(kc, uint64(c.Off)+stroff, uint64(c.Off+c.Size)))) == "com.apple.kernel" {
				headerVM, hoff, found = le.u64(kc, c.Off+8), le.u64(kc, c.Off+16), true
			}
		}
	}
	if !found {
		return nil, errors.New("com.apple.kernel not found in the kernel collection")
	}
	if hoff > uint64(len(kc)) {
		return nil, malformedInput(fmt.Errorf("Mach-O at %#x: truncated header", hoff))
	}
	var segs []kseg
	var uuid []byte
	syms := map[string]uint64{}
	wanted := map[string]bool{}
	for _, n := range slices.Concat(want, fdExports, fdCalls) {
		wanted[n] = true
	}
	for c, err := range codesig.LoadCommands(kc, fmt.Sprintf("Mach-O at %#x", hoff), int(hoff)) {
		if err != nil {
			return nil, malformedInput(err)
		}
		switch {
		case c.Cmd == codesig.LCSegment64 && c.Size >= 72:
			segs = append(segs, kseg{le.u64(kc, c.Off+24), le.u64(kc, c.Off+32), le.u64(kc, c.Off+40), le.u64(kc, c.Off+48)})
		case c.Cmd == codesig.LCUUID && c.Size >= 24:
			uuid = kc[c.Off+8 : c.Off+24]
		case c.Cmd == codesig.LCSymtab && c.Size >= 24:
			symoff, nsyms, stroff := uint64(le.u32(kc, c.Off+8)), uint64(le.u32(kc, c.Off+12)), uint64(le.u32(kc, c.Off+16))
			for k := range nsyms {
				at := symoff + 16*k
				if at+16 > uint64(len(kc)) {
					return nil, malformedInput(errors.New("the symbol table is cut short"))
				}
				if kc[at+4]&0x0E != 0x0E {
					continue
				}
				from := stroff + uint64(le.u32(kc, int(at)))
				if from > uint64(len(kc)) {
					return nil, malformedInput(errors.New("subsection not found"))
				}
				end := bytes.IndexByte(kc[from:], 0)
				if end < 0 {
					return nil, malformedInput(errors.New("subsection not found"))
				}
				if end <= 64 { // no wanted name is longer
					if name := string(kc[from : from+uint64(end)]); wanted[name] {
						syms[name] = le.u64(kc, int(at)+8)
					}
				}
			}
		}
	}
	missing := uuid == nil
	for _, n := range want {
		_, ok := syms[n]
		missing = missing || !ok
	}
	if missing {
		names := make([]string, 0, len(syms))
		for n := range syms {
			names = append(names, n)
		}
		sort.Strings(names)
		for i, n := range names {
			names[i] = "'" + n + "'"
		}
		return nil, fmt.Errorf("kernel entry lacks LC_UUID or symbols (found [%s])", strings.Join(names, ", "))
	}
	read := func(va, n uint64) ([]byte, error) {
		for _, s := range segs {
			if s.vm <= va && va < s.vm+min(s.vs, s.fs) {
				return cut(kc, s.fo+va-s.vm, s.fo+va-s.vm+n), nil
			}
		}
		return nil, fmt.Errorf("address %#x not file-backed in the kernel entry", va)
	}
	id := &Identity{Header: headerVM, Printf: syms["_printf"], Table: syms["_image_activation_callbacks"]}
	copy(id.UUID[:], uuid)
	b, err := read(id.Table, 32)
	if err != nil {
		return nil, err
	}
	if len(b) < 32 {
		return nil, malformedInput(errors.New("the activator table is cut short"))
	}
	words := [4]uint64{le.u64(b, 0), le.u64(b, 8), le.u64(b, 16), le.u64(b, 24)}
	if words[0] == 0 || words[1] == 0 || words[2] == 0 || words[3] != 0 {
		return nil, fmt.Errorf("activator table is not [mach, fat, shell, NULL] (%#x %#x %#x %#x); HaoExec hard-codes that layout",
			words[0], words[1], words[2], words[3])
	}
	copy(id.Acts[:], words[:3])
	for i, s := range slideChecks {
		id.Checks[i] = syms[s]
	}
	id.FD, id.FDOff = execFD(read, segs, syms, id.Acts[2])
	return id, nil
}

func malformedInput(err error) error { return fmt.Errorf("stamp_identity: malformed input: %w", err) }

// execFD gives the exec fd values, or zeros with the reason.
func execFD(read func(va, n uint64) ([]byte, error), segs []kseg, syms map[string]uint64, shell uint64) (fd [14]uint64, off string) {
	var lacking []string
	for _, n := range slices.Concat(fdExports, fdCalls) {
		if _, ok := syms[n]; !ok {
			lacking = append(lacking, n)
		}
	}
	if len(lacking) != 0 {
		return fd, "kernel lacks exported functions the exec fd needs"
	}
	code, err := read(shell, 0x800)
	if err != nil {
		return fd, "" // the Python gives zeros here and says nothing
	}
	tmpl := template()
	var hits []map[string]uint64
	for k := range code {
		if m := match(code, k, shell, tmpl); m != nil {
			hits = append(hits, m)
		}
	}
	if len(hits) != 1 {
		return fd, fmt.Sprintf("%d matches of the setuid-script descriptor code in exec_shell_imgact", len(hits))
	}
	m := hits[0]
	entry := func(va uint64) bool {
		inText := false
		for _, s := range segs {
			inText = inText || s.vm <= va && va < s.vm+min(s.vs, s.fs)
		}
		if !inText {
			return false
		}
		b, err := read(va, 4)
		return err == nil && bytes.Equal(b, []byte{0x55, 0x48, 0x89, 0xe5})
	}
	for _, name := range fdExports {
		if m[name] != syms[name] {
			return fd, name + " is not the call the template names"
		}
	}
	for _, name := range []string{"fp_free", "procfdtbl_releasefd", "fp_drop"} {
		if !entry(m[name]) {
			return fd, fmt.Sprintf("%s at %#x is no function entry", name, m[name])
		}
	}
	if m["ctx"] != m["ctx2"] || m["ip_vp"] != m["ip_vp2"] {
		return fd, "the template's two reads of one field differ"
	}
	// ip_scriptvp: image_params' next pointers after ip_vfs_context are ip_ndp, ip_new_thread, ip_execlabelp,
	// ip_scriptlabelp, then ip_scriptvp. HaoExec uses it only where it holds the very vnode HaoExec recorded when it
	// routed that exec, so a different layout gives no descriptor.
	for _, name := range fdCalls {
		if !entry(syms[name]) {
			return fd, fmt.Sprintf("%s at %#x is no function entry", name, syms[name])
		}
	}
	return [14]uint64{m["_falloc_withinit"], m["procfdtbl_releasefd"], m["fp_drop"], m["_vnops"], syms["_VNOP_OPEN"],
		syms["_VNOP_CLOSE"], m["ctx"], m["ctx"] + 5*8, m["fp_glob"], m["fg_flag"], m["fg_ops"], m["fg_data"], m["fd_lock"], m["ip_vp"]}, ""
}

// block is the identity as the kext's section holds it.
func (id *Identity) block() ([]byte, error) {
	b := make([]byte, 0, stampSize)
	put32 := func(v uint32) { b = append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24)) }
	put64 := func(v uint64) { put32(uint32(v)); put32(uint32(v >> 32)) }
	put32(stampMagic)
	put32(stampVersion)
	b = append(b, id.UUID[:]...)
	put64(id.Header)
	put64(id.Printf)
	put64(id.Table)
	for _, v := range id.Acts {
		put64(v)
	}
	for _, v := range id.Checks {
		put64(v)
	}
	for _, v := range id.FD[:6] {
		put64(v)
	}
	for _, v := range id.FD[6:] {
		if v > 0xFFFFFFFF {
			return nil, malformedInput(errors.New("an offset of the exec fd does not fit 32 bits"))
		}
		put32(uint32(v))
	}
	return b, nil
}

// Stamped gives the kext's executable DATA with the identity in its __hao_identity section.
func (id *Identity) Stamped(data []byte) ([]byte, error) {
	data = bytes.Clone(data)
	var fo, size uint64
	found := false
	for c, err := range codesig.LoadCommands(data, "Mach-O at 0x0", 0) {
		if err != nil {
			return nil, malformedInput(err)
		}
		if c.Cmd != codesig.LCSegment64 || c.Size < 72 {
			continue
		}
		for k := range min(int(le.u32(data, c.Off+64)), (c.Size-72)/80) {
			so := c.Off + 72 + 80*k
			if string(codesig.CString(data[so:so+16])) == "__hao_identity" {
				size, fo, found = le.u64(data, so+40), uint64(le.u32(data, so+48)), true
			}
		}
	}
	if !found || size < stampSize {
		return nil, errors.New("kext has no __hao_identity section")
	}
	if fo+stampSize > uint64(len(data)) {
		return nil, malformedInput(errors.New("the __hao_identity section is outside the file"))
	}
	if magic, version := le.u32(data, int(fo)), le.u32(data, int(fo)+4); magic != stampMagic || version != stampVersion {
		return nil, fmt.Errorf("unexpected identity block %#x/%d", magic, version)
	}
	b, err := id.block()
	if err != nil {
		return nil, err
	}
	copy(data[fo:], b)
	return data, nil
}

// Stamp writes the identity of the kernel collection at COLLECTION into the executable of the HaoExec.kext at KEXT,
// in place, so that HaoExec stays inactive under any other kernel. It gives the line the Python prints.
func Stamp(ctx context.Context, collection, kext string) (string, error) {
	kc, err := os.ReadFile(collection)
	if err != nil {
		return "", err
	}
	if err := context.Cause(ctx); err != nil {
		return "", err
	}
	id, err := KernelIdentity(kc)
	if err != nil {
		return "", err
	}
	binary := filepath.Join(strings.TrimRight(kext, "/"), "Contents/MacOS/HaoExec")
	data, err := os.ReadFile(binary)
	if err != nil {
		return "", err
	}
	stamped, err := id.Stamped(data)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(binary, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return "", err
	}
	_, err = f.Write(stamped)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	line := fmt.Sprintf("stamped %s for kernel %x", kext, id.UUID)
	if id.FDOff != "" {
		line = "stamp_identity: exec fd off: " + id.FDOff + "\n" + line
	}
	return line, nil
}
