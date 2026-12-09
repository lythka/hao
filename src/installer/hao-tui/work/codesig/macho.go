package codesig

import (
	"encoding/binary"
	"fmt"
	"iter"
)

var le, be = binary.LittleEndian, binary.BigEndian

// CPU types and the commands the tools name.
const (
	CPUX8664 = 0x01000007
	CPUARM64 = 0x0100000C

	Magic64 = 0xFEEDFACF

	LCSegment64     = 0x19
	LCSymtab        = 0x2
	LCDysymtab      = 0xB
	LCIDDylib       = 0xD
	LCUUID          = 0x1B
	LCCodeSignature = 0x1D
	LCRpath         = 0x8000001C
	LCMain          = 0x80000028
)

// Cmd is one load command: its type, its offset in the bytes that were walked, and its size.
type Cmd struct {
	Cmd  uint32
	Off  int
	Size int
}

// LoadCommands walks the load commands of the 64-bit Mach-O whose header is at BASE in MO (a thin file, a slice, or
// an entry of a kernel collection); offsets are into MO. It reads only what it has checked and always ends. A
// malformed command ends the walk with an error as its last pair; the commands before it were given first, as
// hao_fat.load_commands gives them. The caller checks the magic, and that a command's size covers the fields it
// reads.
func LoadCommands(mo []byte, what string, base int) iter.Seq2[Cmd, error] {
	return func(yield func(Cmd, error) bool) {
		if base < 0 || base+32 > len(mo) {
			yield(Cmd{}, fmt.Errorf("%s: truncated header", what))
			return
		}
		ncmds, sizeofcmds := int(le.Uint32(mo[base+16:])), int(le.Uint32(mo[base+20:]))
		off, end := base+32, base+32+sizeofcmds
		if end > len(mo) || ncmds > sizeofcmds/8 {
			yield(Cmd{}, fmt.Errorf("%s: load commands overrun the file", what))
			return
		}
		for range ncmds {
			if off+8 > end {
				yield(Cmd{}, fmt.Errorf("%s: load command past sizeofcmds", what))
				return
			}
			cmd, size := le.Uint32(mo[off:]), int(le.Uint32(mo[off+4:]))
			if size < 8 || off+size > end {
				yield(Cmd{}, fmt.Errorf("%s: bad cmdsize %d", what, size))
				return
			}
			if !yield(Cmd{cmd, off, size}, nil) {
				return
			}
			off += size
		}
	}
}

// Commands is LoadCommands read to its end: every command, or the walk's error.
func Commands(mo []byte, what string, base int) ([]Cmd, error) {
	var out []Cmd
	for c, err := range LoadCommands(mo, what, base) {
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// CString is the bytes of B before its first NUL (all of B without one).
func CString(b []byte) []byte {
	for i, c := range b {
		if c == 0 {
			return b[:i]
		}
	}
	return b
}

// sub is B[from:to] as Python slices: the ends are brought inside B, and an empty range is empty.
func sub(b []byte, from, to uint64) []byte {
	n := uint64(len(b))
	from, to = min(from, n), min(to, n)
	if from >= to {
		return nil
	}
	return b[from:to]
}
