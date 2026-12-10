package dsc

import (
	"bufio"
	"bytes"
	"context"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Checked is the record of a check, with the fields of the Python tool's check.py.
type Checked struct {
	RIPOperands   int      `json:"rip_operands"`
	GOTSlotsUsed  int      `json:"got_slots_used"`
	Fixups        int      `json:"fixups"`
	SwiftPointers int      `json:"swift_relative_pointers"`
	Artifacts     []string `json:"decoding_artifacts"` // data inside the code that the disassembler read as instructions
	Errors        []string `json:"errors"`
}

var (
	operandLine = regexp.MustCompile(`^\s*([0-9a-f]+):\s+(\S+)\s.*\(%rip\).*## (0x[0-9a-f]+)`)
	// Instructions Ivy Bridge lacks: AVX2, BMI1 and 2, FMA, MOVBE, and LZCNT and TZCNT, which it would run as BSR and BSF
	// without a word. A cache built for x86_64h may hold them; a library cut for these Macs must not.
	haswellLine = regexp.MustCompile(`^\s*[0-9a-f]+:\s+(?:(?:andn|bextr|blsi|blsr|blsmsk|bzhi|pdep|pext|rorx|sarx|shlx|shrx|mulx|` +
		`lzcnt|tzcnt|movbe)[wlq]?|vfn?m(?:add|sub)\w+|vpbroadcast\w|vperm[dq]|vpermp[sd]|vinserti128|` +
		`vextracti128|vpgather\w+|vgather\w+|vpmaskmov[dq]|vps[lr]lv[dq]|vpsravd)\s`)
)

// disassemble gives the code of FILE as text, a line for each instruction. It is Apple's llvm-objdump, which comes with
// the developer tools: the Go module has no disassembler.
var disassemble = func(ctx context.Context, file string, line func(string)) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/xcrun", "llvm-objdump", "-d", "--no-show-raw-insn", file)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var said bytes.Buffer
	cmd.Stderr = &said
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the check needs llvm-objdump of Apple's developer tools: %w", err)
	}
	r := bufio.NewReaderSize(out, 1<<20)
	for {
		text, err := r.ReadString('\n')
		if text != "" {
			line(strings.TrimRight(text, "\n"))
		}
		if err != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("the check needs llvm-objdump of Apple's developer tools: %w: %s", err, bytes.TrimSpace(said.Bytes()))
	}
	return nil
}

// checked is the file by address.
type checked struct {
	data     []byte
	segments []*macho.Segment
	sections map[string][2]uint64 // by name, the last of a name: address and size
}

func (im *checked) mapped(address uint64) bool {
	for _, s := range im.segments {
		if s.Name != "__LINKEDIT" && s.Addr <= address && address < s.Addr+s.Memsz {
			return true
		}
	}
	return false
}

func (im *checked) read(address, size uint64) ([]byte, error) {
	for _, s := range im.segments {
		if s.Addr <= address && address+size <= s.Addr+s.Filesz {
			if b, ok := part(im.data, s.Offset+address-s.Addr, size); ok {
				return b, nil
			}
		}
	}
	return nil, fmt.Errorf("%#x is not in the file", address)
}

// Check verifies the cut and signed library FILE, whose cut gave REPORT. No instruction may need a newer processor than
// Ivy Bridge. Every operand the code addresses from its own place must land inside one of the file's segments, and one
// that lands in the file's own GOT on a slot that is bound or rebased. A target outside every segment is an error when it
// lies in the cache's shared GOT (a slot the cut missed); elsewhere it is data inside the code read as an instruction,
// and is listed. The Objective-C image info must not say that dyld did libobjc's work. The relative pointers of the
// Swift metadata the runtime reads must land inside the file, an indirect one on a slot that is bound or rebased.
// What is wrong is in Errors; an error is returned when the check itself could not be made.
func Check(ctx context.Context, file string, report *Report) (*Checked, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	f, err := macho.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	im := &checked{data: data, sections: map[string][2]uint64{}}
	var info []byte
	for _, l := range f.Loads {
		if s, ok := l.(*macho.Segment); ok {
			im.segments = append(im.segments, s)
		} else if raw := l.Raw(); len(raw) >= 48 && le.Uint32(raw) == lcDyldInfoOnly {
			info = raw
		}
	}
	for _, s := range f.Sections {
		im.sections[s.Name] = [2]uint64{s.Addr, s.Size}
	}
	fixed, err := im.fixups(info)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	// no region: a cache without a shared GOT (macOS 13); every reference must then land inside the file
	var region [2]uint64
	if v, ok := report.Stats.Get("uniqued_got_region"); ok {
		if pair, ok := v.([]any); ok && len(pair) == 2 {
			for i := range pair {
				if region[i], err = strconv.ParseUint(strings.TrimPrefix(fmt.Sprint(pair[i]), "0x"), 16, 64); err != nil {
					return nil, fmt.Errorf("the record's shared GOT: %w", err)
				}
			}
		}
	}
	var got [2]uint64
	for _, s := range im.segments {
		if s.Name == gotSegment {
			got = [2]uint64{s.Addr, s.Addr + s.Memsz}
			break
		}
	}
	out := &Checked{Artifacts: []string{}, Errors: []string{}, Fixups: len(fixed)}
	used, unbound := map[uint64]bool{}, map[uint64]bool{}
	var missed, haswell []string
	err = disassemble(ctx, file, func(line string) {
		if haswellLine.MatchString(line) {
			haswell = append(haswell, strings.TrimSpace(line))
		}
		if !strings.Contains(line, "(%rip)") {
			return
		}
		m := operandLine.FindStringSubmatch(line)
		if m == nil {
			return
		}
		out.RIPOperands++
		target, _ := strconv.ParseUint(m[3][2:], 16, 64)
		inside := false
		for _, s := range im.segments {
			if s.Name != "__LINKEDIT" && s.Addr <= target && target < s.Addr+s.Memsz {
				inside = true
			}
		}
		switch {
		case got[0] <= target && target < got[1] && (target-got[0])%8 != 0:
			// slots are on 8-byte lines; a hit between them is data inside the code read as an instruction
			out.Artifacts = append(out.Artifacts, strings.TrimSpace(line))
		case got[0] <= target && target < got[1]:
			used[target] = true
			if _, ok := fixed[target]; !ok {
				unbound[target] = true
			}
		case !inside && region[0] <= target && target < region[1]:
			missed = append(missed, strings.TrimSpace(line))
		case !inside:
			out.Artifacts = append(out.Artifacts, strings.TrimSpace(line))
		}
	})
	if err != nil {
		return nil, err
	}
	out.GOTSlotsUsed = len(used)
	slots := make([]uint64, 0, len(unbound))
	for t := range unbound {
		slots = append(slots, t)
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i] < slots[j] })
	for _, t := range slots {
		out.Errors = append(out.Errors, fmt.Sprintf("GOT slot %#x used by code is neither bound nor rebased", t))
	}
	for _, line := range missed {
		out.Errors = append(out.Errors, "code uses a uniqued GOT slot outside the dylib: "+line)
	}
	for _, line := range haswell {
		out.Errors = append(out.Errors, "instruction Ivy Bridge lacks: "+line)
	}
	if s, ok := im.sections["__objc_imageinfo"]; ok {
		b, err := im.read(s[0]+4, 4)
		if err != nil {
			return nil, err
		}
		if flags := le.Uint32(b); flags&0x89 != 0 {
			out.Errors = append(out.Errors, fmt.Sprintf("objc_image_info flags %#x still claim dyld optimization (bits 0, 3, 7)", flags))
		}
	}
	count, swift, err := im.swift(fixed)
	if err != nil {
		return nil, err
	}
	out.SwiftPointers = count
	out.Errors = append(out.Errors, swift...)
	return out, nil
}

// fixups are the addresses the file's dyld info rebases or binds.
func (im *checked) fixups(info []byte) (map[uint64]string, error) {
	fixed := map[uint64]string{}
	if info == nil {
		return fixed, nil
	}
	damaged := errors.New("the fixup opcodes are damaged")
	run := func(off, size uint32, bind bool) error {
		ops, ok := part(im.data, uint64(off), uint64(size))
		if !ok {
			return damaged
		}
		var address uint64
		seg := -1
		at := 0
		num := func() uint64 {
			v, next, err := readUleb(ops, at)
			if err != nil {
				at = len(ops) + 1
				return 0
			}
			at = next
			return v
		}
		mark := func() error {
			if seg < 0 || seg >= len(im.segments) {
				return damaged
			}
			if bind {
				fixed[address] = "bind"
			} else {
				fixed[address] = "rebase"
			}
			address += 8
			return nil
		}
		for at < len(ops) {
			op, imm := ops[at]&0xf0, uint64(ops[at]&0x0f)
			at++
			var err error
			switch {
			case op == 0x00: // done
				return nil
			case !bind && op == 0x10, bind && (op == 0x10 || op == 0x30 || op == 0x50): // type, ordinal
			case bind && op == 0x20:
				num()
			case bind && op == 0x40: // symbol
				end := bytes.IndexByte(ops[min(at, len(ops)):], 0)
				if end < 0 {
					return damaged
				}
				at += end + 1
			case bind && op == 0x60: // addend
				for at < len(ops) && ops[at]&0x80 != 0 {
					at++
				}
				at++
			case !bind && op == 0x20, bind && op == 0x70: // segment and offset
				seg = int(imm)
				if seg >= len(im.segments) {
					return damaged
				}
				address = im.segments[seg].Addr + num()
			case !bind && op == 0x30, bind && op == 0x80:
				address += num()
			case !bind && op == 0x40:
				address += imm * 8
			case !bind && op == 0x50:
				for i := uint64(0); i < imm && err == nil; i++ {
					err = mark()
				}
			case !bind && op == 0x60:
				for i, n := uint64(0), num(); i < n && err == nil && i <= uint64(len(im.data)); i++ {
					err = mark()
				}
			case !bind && op == 0x70, bind && op == 0xa0:
				err = mark()
				address += num()
			case !bind && op == 0x80, bind && op == 0xc0:
				n, skip := num(), num()
				for i := uint64(0); i < n && err == nil && i <= uint64(len(im.data)); i++ {
					err = mark()
					address += skip
				}
			case bind && op == 0x90:
				err = mark()
			case bind && op == 0xb0:
				err = mark()
				address += imm * 8
			default:
				return damaged
			}
			if err != nil || at > len(ops) {
				return damaged
			}
		}
		return nil
	}
	if err := run(le.Uint32(info[8:]), le.Uint32(info[12:]), false); err != nil {
		return nil, err
	}
	if err := run(le.Uint32(info[16:]), le.Uint32(info[20:]), true); err != nil {
		return nil, err
	}
	return fixed, nil
}

// swift checks the relative pointers of the Swift metadata the runtime reads: conformance records (protocol, type,
// witness table), type descriptors (parent, name), field descriptors, and every symbolic reference in the mangled
// names of __swift5_typeref.
func (im *checked) swift(fixed map[uint64]string) (count int, problems []string, err error) {
	fail := func(e error) {
		if err == nil {
			err = e
		}
	}
	i32 := func(at uint64) int64 {
		b, e := im.read(at, 4)
		if e != nil {
			fail(e)
			return 0
		}
		return int64(int32(le.Uint32(b)))
	}
	zero := func(at uint64) bool {
		b, e := im.read(at, 8)
		if e != nil {
			fail(e)
			return false
		}
		return le.Uint64(b) == 0
	}
	isFixed := func(at uint64) bool { _, ok := fixed[at]; return ok }
	relative := func(at uint64, indirectable bool, what string) (uint64, bool) {
		count++
		offset := i32(at)
		if offset == 0 {
			return 0, false
		}
		target := at + uint64(offset)
		if indirectable {
			target = at + uint64(offset&^1)
		}
		if !im.mapped(target) {
			problems = append(problems, fmt.Sprintf("%s at %#x -> %#x outside the dylib", what, at, target))
			return 0, false
		}
		if indirectable && offset&1 != 0 {
			if !isFixed(target) && zero(target) {
				problems = append(problems, fmt.Sprintf("%s at %#x: indirect slot %#x is neither bound nor rebased", what, at, target))
			}
			return 0, false
		}
		return target, true
	}
	relativeIndirect := func(at uint64) {
		count++
		target := at + uint64(i32(at))
		if !im.mapped(target) {
			problems = append(problems, fmt.Sprintf("indirect symbolic reference at %#x -> %#x outside the dylib", at, target))
		} else if !isFixed(target) && zero(target) {
			problems = append(problems, fmt.Sprintf("indirect symbolic reference at %#x: slot %#x unbound", at, target))
		}
	}
	u := func(at, size uint64) uint64 {
		b, e := im.read(at, size)
		if e != nil {
			fail(e)
			return 0
		}
		if size == 2 {
			return uint64(le.Uint16(b))
		}
		return uint64(le.Uint32(b))
	}

	s := im.sections["__swift5_proto"]
	for at := s[0]; at < s[0]+s[1] && err == nil; at += 4 {
		record, ok := relative(at, false, "conformance record")
		if !ok {
			continue
		}
		relative(record, true, "conformance protocol")
		switch kind := u(record+12, 4) >> 3 & 7; kind { // a type descriptor, direct or through a slot
		case 0:
			relative(record+4, false, "conformance type")
		case 1:
			relativeIndirect(record + 4)
		}
		relative(record+8, false, "witness table pattern")
	}
	s = im.sections["__swift5_types"]
	for at := s[0]; at < s[0]+s[1] && err == nil; at += 4 {
		offset := i32(at)
		target := at + uint64(offset&^3)
		count++
		if !im.mapped(target) {
			problems = append(problems, fmt.Sprintf("type record at %#x -> %#x outside the dylib", at, target))
			continue
		}
		if offset&3 != 0 {
			if !isFixed(target) {
				problems = append(problems, fmt.Sprintf("type record at %#x: indirect slot unbound", at))
			}
			continue
		}
		relative(target+4, true, "type parent")
		relative(target+8, false, "type name")
	}
	if s, ok := im.sections["__swift5_typeref"]; ok {
		for at := s[0]; at < s[0]+s[1] && err == nil; {
			b, e := im.read(at, 1)
			if e != nil {
				fail(e)
				break
			}
			switch c := b[0]; {
			case c == 0:
				at++
			case c == 0x02 || c == 0x0a:
				relativeIndirect(at + 1)
				at += 5
			case c <= 0x17:
				relative(at+1, false, fmt.Sprintf("symbolic reference %#x", c))
				at += 5
			case c <= 0x1f:
				at += 9
			default:
				at++
			}
		}
	}
	s = im.sections["__swift5_fieldmd"]
	for at := s[0]; at < s[0]+s[1] && err == nil; {
		relative(at, false, "field descriptor type name")
		relative(at+4, false, "field descriptor superclass")
		size, fields := u(at+10, 2), u(at+12, 4)
		for i := uint64(0); i < fields && err == nil; i++ {
			field := at + 16 + i*size
			relative(field+4, false, "field type name")
			relative(field+8, false, "field name")
		}
		at += 16 + fields*size
	}
	return count, problems, err
}
