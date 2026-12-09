package runtime

import (
	"errors"
	"fmt"
	"iter"
	"strings"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// The stub's load-time identity, by rule (stub_identity_gate.py RULES): for each load command type of a program's arm
// slice, whether the stub copies it, derives its own from it, leaves it out, or the program is refused. A type the
// table does not name is refused: a new type must be decided, not carried or dropped by default. Only what the stub
// maker reads of the table is here: the action of each type, and the reason of each refusal.
type rule struct{ name, action, reason string }

var rules = map[uint32]rule{
	0x32:       {"LC_BUILD_VERSION", "copy", ""},
	0x24:       {"LC_VERSION_MIN_MACOSX", "derive", ""},
	0x25:       {"LC_VERSION_MIN_IPHONEOS", "refuse", "not a macOS executable"},
	0x2F:       {"LC_VERSION_MIN_TVOS", "refuse", "not a macOS executable"},
	0x30:       {"LC_VERSION_MIN_WATCHOS", "refuse", "not a macOS executable"},
	0x2A:       {"LC_SOURCE_VERSION", "copy", ""},
	0x8000001C: {"LC_RPATH", "copy", ""},
	0x27:       {"LC_DYLD_ENVIRONMENT", "copy", ""},
	0xE:        {"LC_LOAD_DYLINKER", "copy", ""},
	0x80000028: {"LC_MAIN", "derive", ""},
	0x19:       {"LC_SEGMENT_64", "derive", ""},
	0x1B:       {"LC_UUID", "derive", ""},
	0x1D:       {"LC_CODE_SIGNATURE", "derive", ""},
	0xC:        {"LC_LOAD_DYLIB", "derive", ""},
	0x80000018: {"LC_LOAD_WEAK_DYLIB", "derive", ""},
	0x8000001F: {"LC_REEXPORT_DYLIB", "derive", ""},
	0x80000023: {"LC_LOAD_UPWARD_DYLIB", "derive", ""},
	0x20:       {"LC_LAZY_LOAD_DYLIB", "derive", ""},
	0x2:        {"LC_SYMTAB", "deny", ""},
	0xB:        {"LC_DYSYMTAB", "deny", ""},
	0x26:       {"LC_FUNCTION_STARTS", "deny", ""},
	0x29:       {"LC_DATA_IN_CODE", "deny", ""},
	0x3A:       {"LC_ATOM_INFO", "deny", ""},
	0x80000033: {"LC_DYLD_EXPORTS_TRIE", "deny", ""},
	0x80000034: {"LC_DYLD_CHAINED_FIXUPS", "deny", ""},
	0x22:       {"LC_DYLD_INFO", "deny", ""},
	0x80000022: {"LC_DYLD_INFO_ONLY", "deny", ""},
	0x2B:       {"LC_DYLIB_CODE_SIGN_DRS", "deny", ""},
	0x2E:       {"LC_LINKER_OPTIMIZATION_HINT", "deny", ""},
	0x1E:       {"LC_SEGMENT_SPLIT_INFO", "deny", ""},
	0x2D:       {"LC_LINKER_OPTION", "deny", ""},
	0x31:       {"LC_NOTE", "deny", ""},
	0x2C:       {"LC_ENCRYPTION_INFO_64", "deny", ""},
	0x21:       {"LC_ENCRYPTION_INFO", "deny", ""},
	0x4:        {"LC_THREAD", "refuse", "an arm64 thread state the kernel would start"},
	0x5:        {"LC_UNIXTHREAD", "refuse", "an arm64 entry state the kernel would start (hao-embed needs LC_MAIN)"},
	0x1:        {"LC_SEGMENT", "refuse", "a 32-bit segment"},
	0xD:        {"LC_ID_DYLIB", "refuse", "an executable that is also a dylib: the stub cannot be the dylib"},
	0x80000035: {"LC_FILESET_ENTRY", "refuse", "a kernel collection"},
}

const (
	mhPIE         = 0x200000
	mhPolicyFlags = mhPIE | 0x20000 | 0x1000000 // PIE, ALLOW_STACK_EXECUTION, NO_HEAP_EXECUTION: what the kernel reads at exec
)

// CodeDirectory flags the stub copies (the kernel's treatment of invalid pages), in the order of their bits.
var csCopiedFlags = []struct {
	bit  uint32
	name string
}{{0x100, "hard"}, {0x200, "kill"}, {0x1000, "enforcement"}}

// commands walks the load commands of a thin 64-bit Mach-O; anything else is an error first.
func commands(mo []byte, what string) iter.Seq2[codesig.Cmd, error] {
	if len(mo) < 32 || le.Uint32(mo) != codesig.Magic64 {
		return func(yield func(codesig.Cmd, error) bool) {
			yield(codesig.Cmd{}, fmt.Errorf("%s: not a thin 64-bit Mach-O", what))
		}
	}
	return codesig.LoadCommands(mo, what, 0)
}

// checkRules refuses an arm slice with a load command the stub cannot reproduce: a type the rules do not name, a
// refused one, or an encrypted range; and one that is not position independent.
func checkRules(mo []byte) error {
	const what = "arm slice"
	for c, err := range commands(mo, what) {
		if err != nil {
			return err
		}
		r, ok := rules[c.Cmd]
		if !ok {
			return fmt.Errorf("%s: load command 0x%x has no stub identity rule (tools/stub_identity_gate.py RULES)", what, c.Cmd)
		}
		if r.action == "refuse" {
			return fmt.Errorf("%s: %s: %s", what, r.name, r.reason)
		}
		if (c.Cmd == 0x2C || c.Cmd == 0x21) && c.Size >= 20 && le.Uint32(mo[c.Off+16:]) != 0 {
			return fmt.Errorf("%s: %s cryptid nonzero: the program's code is encrypted", what, r.name)
		}
	}
	if le.Uint32(mo[24:])&mhPIE == 0 {
		return fmt.Errorf("%s: not MH_PIE (the stub is position independent)", what)
	}
	return nil
}

// decode is bytes.decode(errors="replace"): what is not UTF-8 becomes U+FFFD, byte by byte.
func decode(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var s strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		s.WriteRune(r)
		b = b[n:]
	}
	return s.String()
}

// lcStr is the string a load command B names at the offset its field at 8 gives.
func lcStr(b []byte) string {
	if len(b) < 12 {
		return ""
	}
	o := int(le.Uint32(b[8:]))
	if o < 8 || o >= len(b) {
		return ""
	}
	return decode(codesig.CString(b[o:]))
}

// cdFlags gives the flags of the primary CodeDirectory of the thin Mach-O MO; 0 without one.
func cdFlags(mo []byte) (uint32, error) {
	short := errors.New("the code signature's index is cut short")
	for c, err := range commands(mo, "Mach-O") {
		if err != nil {
			return 0, err
		}
		if c.Cmd != codesig.LCCodeSignature {
			continue
		}
		if c.Size < 16 {
			return 0, short
		}
		base, length := uint64(le.Uint32(mo[c.Off+8:])), uint64(le.Uint32(mo[c.Off+12:]))
		n := uint64(len(mo))
		if base+length > n || length < 12 {
			return 0, nil
		}
		count := uint64(be.Uint32(mo[base+8:]))
		for k := range count {
			if base+20+8*k > n {
				return 0, short
			}
			if be.Uint32(mo[base+12+8*k:]) == 0 {
				cd := base + uint64(be.Uint32(mo[base+16+8*k:]))
				if cd+24 > n {
					return 0, short
				}
				return be.Uint32(mo[cd+12:]), nil
			}
		}
	}
	return 0, nil
}
