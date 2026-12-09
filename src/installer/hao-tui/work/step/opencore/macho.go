package opencore

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// What the kernel repairs read of a kernel collection: its load commands, its fileset members and their segments. A
// collection is a thin little-endian 64-bit Mach-O; every read is checked against the length of the file, so a cut or
// crafted collection is refused and never read past its end.

const (
	lcSegment64    = 0x19
	lcUUID         = 0x1b
	lcSymtab       = 0x2
	lcFilesetEntry = 0x80000035
	kernelMember   = "com.apple.kernel"
)

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type loadCommand struct {
	cmd       uint32
	pos, size int
}

func u32(data []byte, at int) (uint32, bool) {
	if at < 0 || at+4 > len(data) {
		return 0, false
	}
	return binary.LittleEndian.Uint32(data[at:]), true
}

func u64(data []byte, at int) (uint64, bool) {
	if at < 0 || at+8 > len(data) {
		return 0, false
	}
	return binary.LittleEndian.Uint64(data[at:]), true
}

// cstring is the text up to the first NUL of DATA.
func cstring(data []byte) string {
	if i := strings.IndexByte(string(data), 0); i >= 0 {
		data = data[:i]
	}
	return string(data)
}

// loadCommands lists the load commands of the Mach-O at OFFSET. INTEL also asks for the x86_64 CPU type, as the binder
// does; the recorded binding asks for the magic number only and that the commands fill their stated size exactly.
func loadCommands(data []byte, offset int, intel bool) ([]loadCommand, error) {
	magic, ok := u32(data, offset)
	cpu, ok2 := u32(data, offset+4)
	if offset < 0 || !ok || !ok2 || offset+32 > len(data) || magic != 0xfeedfacf || (intel && cpu != 0x1000007) {
		if intel {
			return nil, fmt.Errorf("no thin x86_64 Mach-O header at %#x", offset)
		}
		return nil, errors.New("Expected a little-endian 64-bit Mach-O")
	}
	count, _ := u32(data, offset+16)
	size, _ := u32(data, offset+20)
	pos, end := offset+32, offset+32+int(size)
	if end > len(data) {
		return nil, errors.New("Truncated Mach-O commands")
	}
	var out []loadCommand
	for range count {
		cmd, ok := u32(data, pos)
		length, ok2 := u32(data, pos+4)
		if !ok || !ok2 || length < 8 || pos+int(length) > end {
			if intel {
				return nil, fmt.Errorf("bad load command size at %#x", pos)
			}
			return nil, errors.New("Invalid Mach-O command size")
		}
		out = append(out, loadCommand{cmd, pos, int(length)})
		pos += int(length)
	}
	if !intel && pos != end {
		return nil, errors.New("Mach-O command count/size mismatch")
	}
	return out, nil
}

// segment is one LC_SEGMENT_64 as it is placed.
type segment struct {
	name                        string
	address, size, offset, file uint64
	pos, length                 int // of the load command
}

func segmentOf(data []byte, c loadCommand) (segment, error) {
	if c.size < 72 {
		return segment{}, errors.New("a segment command is too short")
	}
	s := segment{name: cstring(data[c.pos+8 : c.pos+24]), pos: c.pos, length: c.size}
	s.address, _ = u64(data, c.pos+24)
	s.size, _ = u64(data, c.pos+32)
	s.offset, _ = u64(data, c.pos+40)
	s.file, _ = u64(data, c.pos+48)
	return s, nil
}

// within says that [start, start+length) is inside a file of SIZE bytes, without overflow.
func within(start, length uint64, size int) bool {
	return start <= uint64(size) && length <= uint64(size)-start
}

// filesetEntry is one LC_FILESET_ENTRY: a member's name and where its own Mach-O header is.
type filesetEntry struct {
	name            string
	address, offset uint64
}

func filesetEntries(data []byte, intel bool) ([]filesetEntry, error) {
	cmds, err := loadCommands(data, 0, intel)
	if err != nil {
		return nil, err
	}
	var out []filesetEntry
	seen := map[string]bool{}
	for _, c := range cmds {
		if c.cmd != lcFilesetEntry {
			continue
		}
		nameAt, ok := u32(data, c.pos+24)
		if c.size < 28 || !ok || int(nameAt) > c.size {
			return nil, errors.New("a fileset entry is too short")
		}
		e := filesetEntry{name: cstring(data[c.pos+int(nameAt) : c.pos+c.size])}
		e.address, _ = u64(data, c.pos+8)
		e.offset, _ = u64(data, c.pos+16)
		if e.name == "" || seen[e.name] {
			if intel {
				return nil, errors.New("missing or duplicate fileset entry name")
			}
			return nil, errors.New("Missing or duplicate fileset identifier")
		}
		if e.offset > uint64(len(data)) {
			return nil, fmt.Errorf("fileset member %s starts past the end of the collection", e.name)
		}
		seen[e.name] = true
		out = append(out, e)
	}
	return out, nil
}

// num is a whole number as JSON keeps it.
func num(v uint64) json.Number { return json.Number(strconv.FormatUint(v, 10)) }

// hexText is Python's hex().
func hexText(v uint64) string { return "0x" + strconv.FormatUint(v, 16) }

// parseAddress is Python's int(TEXT, 0) for the addresses and offsets of the recipes and records: never negative.
func parseAddress(v any) (uint64, error) {
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("expected a number as text, found %v", v)
	}
	n, err := strconv.ParseUint(s, 0, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not an address or offset", s)
	}
	return n, nil
}

// sameJSON compares two JSON values as Python compares what it read: objects without regard to the order of their
// keys, whole numbers exactly (an address past 2^53 is never rounded), other numbers by value.
func sameJSON(a, b any) bool {
	switch x := a.(type) {
	case *pyjson.Object:
		y, ok := b.(*pyjson.Object)
		if !ok || x == nil || y == nil {
			return ok && x == nil && y == nil
		}
		keys := x.Keys()
		if len(keys) != len(y.Keys()) {
			return false
		}
		for _, k := range keys {
			if !y.Has(k) || !sameJSON(x.Get(k), y.Get(k)) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameJSON(x[i], y[i]) {
				return false
			}
		}
		return true
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		whole := func(n json.Number) bool { return !strings.ContainsAny(string(n), ".eE") }
		if whole(x) && whole(y) {
			return strings.TrimPrefix(string(x), "+") == strings.TrimPrefix(string(y), "+")
		}
		f, err1 := x.Float64()
		g, err2 := y.Float64()
		return err1 == nil && err2 == nil && f == g
	}
	return a == b
}

// comparePaths orders two relative paths as Python orders Path objects: name by name, not as whole text.
func comparePaths(a, b string) int {
	x, y := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(x) && i < len(y); i++ {
		if c := strings.Compare(x[i], y[i]); c != 0 {
			return c
		}
	}
	return len(x) - len(y)
}
