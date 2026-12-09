package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// The fix of x86_64 dyld's PID-1 boot-spec stage count (dyld-ignition-fix.py). macOS 27.x x86_64 dyld carries
// libignition; its __boot_spec_local (a name, then an array of stage pointers, then the stage count) lists N stages
// but stores N+1, so after the last stage PID 1 faults. The table is found by symbol, the stage pointers are checked
// to point at __stage_* symbols, and the count is set to N in the x86_64 slice only. That slice is signed ad hoc
// again with its own identifier; every other slice is copied byte for byte.

const defaultDyldIdent = "com.apple.darwin.ignition"

// analyse finds the stage count of a thin x86_64 dyld: its offset, the stages before it, and its value.
func analyse(thin []byte) (countOff int, stages []string, count uint64, err error) {
	type seg struct{ va, vs, fo, fs uint64 }
	var segs []seg
	syms, order := map[string]uint64{}, []string{}
	for c, err := range codesig.LoadCommands(thin, "dyld", 0) {
		if err != nil {
			return 0, nil, 0, err
		}
		switch c.Cmd {
		case codesig.LCSegment64:
			if c.Size < 56 {
				return 0, nil, 0, errors.New("a segment command is cut short")
			}
			segs = append(segs, seg{u64(thin, c.Off+24), u64(thin, c.Off+32), u64(thin, c.Off+40), u64(thin, c.Off+48)})
		case codesig.LCSymtab:
			if c.Size < 24 {
				return 0, nil, 0, errors.New("the symbol table command is cut short")
			}
			symoff, nsyms, stroff := uint64(u32(thin, c.Off+8)), uint64(u32(thin, c.Off+12)), uint64(u32(thin, c.Off+16))
			for k := range nsyms {
				at := symoff + 16*k
				if at+16 > uint64(len(thin)) {
					return 0, nil, 0, errors.New("the symbol table is cut short")
				}
				if thin[at+4]&0x0E != 0x0E { // N_SECT
					continue
				}
				from := stroff + uint64(le.Uint32(thin[at:]))
				if from > uint64(len(thin)) {
					return 0, nil, 0, errors.New("a symbol's name is outside the file")
				}
				end := bytes.IndexByte(thin[from:], 0)
				if end < 0 {
					return 0, nil, 0, errors.New("a symbol's name does not end")
				}
				name := decode(thin[from : from+uint64(end)])
				if _, ok := syms[name]; !ok {
					order = append(order, name)
				}
				syms[name] = le.Uint64(thin[at+8:])
			}
		}
	}
	spec, ok := syms["__boot_spec_local"]
	if !ok {
		return 0, nil, 0, errors.New("no __boot_spec_local symbol")
	}
	stageNames := map[uint64]string{}
	for _, name := range order {
		if strings.HasPrefix(name, "__stage_") {
			stageNames[syms[name]] = name
		}
	}
	base := uint64(0)
	found := false
	for _, s := range segs {
		if s.va <= spec && spec < s.va+min(s.vs, s.fs) {
			base, found = s.fo+spec-s.va+0x18, true
			break
		}
	}
	if !found {
		return 0, nil, 0, fmt.Errorf("%#x not in a file-backed segment", spec)
	}
	word := func(at uint64) (uint64, error) {
		if at+8 < at || at+8 > uint64(len(thin)) {
			return 0, errors.New("the stage table is outside the file")
		}
		return le.Uint64(thin[at:]), nil
	}
	for len(stages) < 64 {
		w, err := word(base + 8*uint64(len(stages)))
		if err != nil {
			return 0, nil, 0, err
		}
		if w>>63 != 0 { // chained-fixup bind: not a stage pointer
			break
		}
		name, ok := stageNames[w&0xFFFFFFFFF]
		if !ok {
			break
		}
		stages = append(stages, name)
	}
	if len(stages) == 0 {
		return 0, nil, 0, errors.New("no stage pointers after __boot_spec_local")
	}
	at := base + 8*uint64(len(stages))
	if count, err = word(at); err != nil {
		return 0, nil, 0, err
	}
	return int(at), stages, count, nil
}

// fixDyld gives the dyld DATA (the file at SRC) with the x86_64 slice's stage count fixed and that slice signed
// again. affected is false, with no bytes, when the count is already right.
func fixDyld(ctx context.Context, src string, data []byte) (fixed []byte, affected bool, err error) {
	var x86 [][]byte
	for _, s := range codesig.Slices(data) {
		if s.CPU == codesig.CPUX8664 {
			x86 = append(x86, s.Data)
		}
	}
	if len(x86) != 1 {
		return nil, false, fmt.Errorf("%s: no single x86_64 slice", src)
	}
	thin := bytes.Clone(x86[0])
	countOff, stages, count, err := analyse(thin)
	if err != nil {
		return nil, false, fmt.Errorf("%s: layout not recognised: %w", src, err)
	}
	if count == uint64(len(stages)) {
		return nil, false, nil
	}
	if count != uint64(len(stages))+1 {
		return nil, false, fmt.Errorf("unexpected count %d for %d stages", count, len(stages))
	}
	le.PutUint64(thin[countOff:], uint64(len(stages)))
	// the slice's own identifier, from the signature it came with
	ident := defaultDyldIdent
	if off, size, ok, err := codesig.SignatureRange(thin); err == nil && ok && uint64(off)+uint64(size) <= uint64(len(thin)) {
		if s, err := codesig.Parse(thin[off : uint64(off)+uint64(size)]); err == nil {
			ident = strings.TrimSpace(string(s.Ident))
		}
	}
	dir, err := codesig.NewPrivate("hao-dyld.")
	if err != nil {
		return nil, false, err
	}
	defer dir.Remove()
	file := filepath.Join(dir.Name, "dyld-x86_64")
	if err := os.WriteFile(file, thin, 0o600); err != nil {
		return nil, false, err
	}
	if err := dir.Created(file); err != nil {
		return nil, false, err
	}
	if err := dir.Check(file); err != nil {
		return nil, false, err
	}
	if err := codesig.AdHoc(ctx, file, ident, nil, nil, ""); err != nil {
		return nil, false, err
	}
	if err := dir.Check(); err != nil {
		return nil, false, err
	}
	signed, err := os.ReadFile(file)
	if err != nil {
		return nil, false, err
	}
	fixed, err = codesig.ReplaceSlice(data, codesig.CPUX8664, signed)
	return fixed, true, err
}
