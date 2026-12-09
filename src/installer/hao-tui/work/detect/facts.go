// Package detect works out what a Mac needs: it reads the Mac hao runs on (tools/hao/src/detect.py), composes a target for
// any model from OCLP's model table and the packs (compose.py), and answers what an installer for a chosen Mac is made of
// (chosen.py): the assembly, the target, the set and the release as that image sees it. The files it writes are the
// Python's, byte for byte: later steps read them and their checksums.
package detect

import (
	"context"
	"encoding/binary"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Patience is how long one of macOS's tools may take to answer.
const Patience = 120 * time.Second

// Device is one PCI device of the Mac. Role is gpu, wifi, audio, ethernet or empty; Name may be empty.
type Device struct {
	Vendor, Device, Class string // four hexadecimal digits each
	Role, Name            string
}

// Facts is what a running Mac says about itself.
type Facts struct {
	Model    string
	Board    string // empty on a machine without a board id (Apple silicon)
	CPU      string
	Memory   int64
	Machine  string // uname -m: x86_64 on an Intel Mac
	Devices  []Device
	Firmware string   // the firmware's vendor: Apple on a Mac, the maker's name on a PC, EDK II in a virtual machine
	Features []string // the CPU's instruction sets, upper case; empty where the kernel names none
}

var roles = map[string]string{"0300": "gpu", "0380": "gpu", "0280": "wifi", "0403": "audio", "0200": "ethernet"}

// reader asks macOS's tools, each within Patience.
type reader struct {
	ctx      context.Context
	h        engine.Host
	patience time.Duration
}

func (r reader) run(argv ...string) ([]byte, error) {
	ctx, done := context.WithTimeout(r.ctx, r.patience)
	defer done()
	out, err := r.h.Run(ctx, argv...)
	if r.ctx.Err() != nil {
		return nil, context.Cause(r.ctx)
	}
	if ctx.Err() != nil {
		return nil, &toolError{argv: argv, slow: true}
	}
	if err != nil {
		return nil, &toolError{argv: argv, err: err}
	}
	return out, nil
}

func (r reader) text(argv ...string) (string, error) {
	out, err := r.run(argv...)
	return strings.TrimSpace(strings.ToValidUTF8(string(out), "�")), err
}

// plist is the property list a tool printed. EMPTY: no output is an answer, nil (ioreg prints nothing when nothing matches).
func (r reader) plist(empty bool, argv ...string) (any, error) {
	out, err := r.run(argv...)
	if err != nil {
		return nil, err
	}
	if empty && len(strings.TrimSpace(string(out))) == 0 {
		return nil, nil
	}
	v, err := engine.DecodePlist(out)
	if err != nil {
		return nil, &toolError{argv: argv, nonsense: true}
	}
	return v, nil
}

// toolError is a tool of macOS that failed, took too long or printed something else than it should.
type toolError struct {
	argv           []string
	err            error
	slow, nonsense bool
}

func (e *toolError) Error() string { return toolWords(e) }
func (e *toolError) Unwrap() error { return e.err }

// Read asks this Mac what it is: sysctl for the model and the processor, ioreg for the board, the PCI devices (graphics,
// Wi-Fi, sound, network) and the firmware, uname for the kind of processor. It changes nothing and needs no administrator;
// /usr/sbin/sysctl, /usr/sbin/ioreg and /usr/bin/uname are in a Recovery too. A tool that fails, hangs or answers nonsense is
// a Stop, except where a Mac may rightly have no answer: the processor's features and the firmware's vendor.
func Read(ctx context.Context, h engine.Host) (Facts, error) {
	return read(reader{ctx, h, Patience})
}

func read(r reader) (Facts, error) {
	var f Facts
	var err error
	fail := func(err error) (Facts, error) {
		var t *toolError
		if errors.As(err, &t) {
			return Facts{}, unreadable(t)
		}
		return Facts{}, err
	}
	if f.Model, err = r.text("sysctl", "-n", "hw.model"); err != nil {
		return fail(err)
	}
	if f.Model == "" {
		return fail(&toolError{argv: []string{"sysctl", "-n", "hw.model"}, nonsense: true})
	}
	if f.CPU, err = r.text("sysctl", "-n", "machdep.cpu.brand_string"); err != nil {
		return fail(err)
	}
	mem, err := r.text("sysctl", "-n", "hw.memsize")
	if err != nil {
		return fail(err)
	}
	if n, err := strconv.ParseInt(mem, 10, 64); err == nil && n >= 0 {
		f.Memory = n
	}
	pe, err := r.plist(false, "ioreg", "-a", "-r", "-d", "1", "-c", "IOPlatformExpertDevice")
	if err != nil {
		return fail(err)
	}
	f.Board = text(first(pe)["board-id"])
	pci, err := r.plist(true, "ioreg", "-a", "-r", "-c", "IOPCIDevice")
	if err != nil {
		return fail(err)
	}
	if _, ok := pci.([]any); pci != nil && !ok {
		return fail(&toolError{argv: []string{"ioreg", "-a", "-r", "-c", "IOPCIDevice"}, nonsense: true})
	}
	for _, x := range list(pci) {
		d, _ := x.(map[string]any)
		vendor, ok1 := le(d["vendor-id"])
		device, ok2 := le(d["device-id"])
		class, ok3 := le(d["class-code"])
		if !ok1 || !ok2 || !ok3 {
			continue
		}
		c := hex4(class >> 8)
		name := text(d["model"])
		if name == "" {
			name = text(d["IOName"])
		}
		if name == "" {
			name = text(d["name"])
		}
		f.Devices = append(f.Devices, Device{Vendor: hex4(vendor), Device: hex4(device), Class: c, Role: roles[c], Name: name})
	}
	if f.Machine, err = r.text("uname", "-m"); err != nil {
		return fail(err)
	}
	if f.Firmware, err = r.firmware(); err != nil {
		return fail(err)
	}
	if f.Features, err = r.features(); err != nil {
		return fail(err)
	}
	return f, nil
}

// firmware is the vendor in the device tree's /efi node, UTF-16. OpenCore's SMBIOS does not change it, so it tells a real
// Mac from a machine dressed as one. Empty where there is no such node; only an ended context is an error.
func (r reader) firmware() (string, error) {
	node, err := r.plist(false, "ioreg", "-a", "-r", "-p", "IODeviceTree", "-n", "efi", "-d", "1")
	if err != nil {
		return "", r.ctx.Err()
	}
	raw := first(node)["firmware-vendor"]
	b, ok := raw.([]byte)
	if !ok {
		return text(raw), nil
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return strings.TrimSpace(strings.TrimRight(string(utf16.Decode(u)), "\x00")), nil
}

// features are the processor's feature flags, upper case and sorted: what tells a Broadwell from an Ivy Bridge.
func (r reader) features() ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, key := range []string{"machdep.cpu.features", "machdep.cpu.leaf7_features"} {
		s, err := r.text("sysctl", "-n", key)
		if err != nil {
			if r.ctx.Err() != nil {
				return nil, context.Cause(r.ctx)
			}
			continue
		}
		for _, f := range strings.Fields(strings.ToUpper(s)) {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// first is the entry ioreg printed: the first of its list, or the dictionary itself.
func first(v any) map[string]any {
	switch v := v.(type) {
	case []any:
		if len(v) > 0 {
			m, _ := v[0].(map[string]any)
			return m
		}
	case map[string]any:
		return v
	}
	return nil
}

// text is an ioreg property as text: data up to its first NUL, or a string.
func text(v any) string {
	switch v := v.(type) {
	case []byte:
		s, _, _ := strings.Cut(string(v), "\x00")
		return strings.ToValidUTF8(s, "�")
	case string:
		return v
	}
	return ""
}

// le is an ioreg data property as a number: little-endian, as vendor-id and class-code are.
func le(v any) (uint32, bool) {
	switch v := v.(type) {
	case []byte:
		var b [4]byte
		copy(b[:], v)
		return binary.LittleEndian.Uint32(b[:]), true
	case int64:
		return uint32(v), true
	case uint64:
		return uint32(v), true
	case int:
		return uint32(v), true
	}
	return 0, false
}

func hex4(n uint32) string {
	const digits = "0123456789abcdef"
	n &= 0xffff
	return string([]byte{digits[n>>12], digits[n>>8&15], digits[n>>4&15], digits[n&15]})
}
