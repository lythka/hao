package cachefix

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
)

// The two repairs of native code that tools/metal-fixes (mps-plan) and tools/audiomxd-fix (plan) plan for the step.
// Each finds its place by the shape of the code and checks what the code refers to through the cache; no offset of one
// build is stored.

// MPS: tools/metal-fixes/lib/mps_matrix_initializer.py.
const (
	mpsImage    = "/System/Library/Frameworks/MetalPerformanceShaders.framework/Versions/A/Frameworks/MPSNDArray.framework/Versions/A/MPSNDArray"
	mpsClass    = "MPSMatrixMultiplication"
	mpsSelector = "initWithDevice:transposeLeft:transposeRight:resultRows:resultColumns:interiorColumns:alpha:beta:"
	// add eax,-26 / cmp eax,-9 / ja skip become -25 / -8, the same branch target
	mpsAdd, mpsCmp = 12, 15
	// the start of the RIP-relative fields of the class reference and the selector reference
	mpsClassRef, mpsSelRef = 21, 33
)

// mpsOriginal is the device-family decision and the native MPSMatrix construction of
// -[MPSNDArrayMatrixMultiplication initWithDevice:sourceCount:] as inspected in 26A428; its RIP-relative fields
// (class reference 21, objc_alloc stub 26, selector reference 33, the constant 1.0 48, objc_msgSend 71, the ivar offset
// 78) differ between builds and match any bytes.
var (
	mpsOriginal = unhex("4a8b043b8b80c005000083c0e683f8f77744" + "488b3d2c3af62be88b801f00488b35b0685d2d0f57c00f110424" +
		"f20f100569f719004889c74c89f231c94531c04531c90f28c8" + "ff157273f82b488b0d33c88b2f4889040b")
	mpsFixed = func() []byte {
		b := bytes.Clone(mpsOriginal)
		b[mpsAdd], b[mpsCmp] = 0xe7, 0xf8
		return b
	}()
	mpsShape = func() shape {
		s := make(shape, len(mpsOriginal))
		for i := range s {
			s[i] = &mpsOriginal[i]
		}
		for _, field := range []int{21, 26, 33, 48, 71, 78} {
			clear(s[field : field+4])
		}
		s[mpsAdd], s[mpsCmp] = nil, nil
		return s
	}()
)

// mpsContext is find_context: the place of the one original or repaired context in CODE, and whether it is repaired.
func mpsContext(code []byte) (int, bool, error) {
	var original, repaired []int
	immediate := func(at []byte) bool {
		return (at[mpsAdd] == mpsOriginal[mpsAdd] || at[mpsAdd] == mpsFixed[mpsAdd]) && (at[mpsCmp] == mpsOriginal[mpsCmp] || at[mpsCmp] == mpsFixed[mpsCmp])
	}
	for _, at := range mpsShape.matches(code, immediate) {
		switch add, cmp := code[at+mpsAdd], code[at+mpsCmp]; {
		case add == mpsOriginal[mpsAdd] && cmp == mpsOriginal[mpsCmp]:
			original = append(original, at)
		case add == mpsFixed[mpsAdd] && cmp == mpsFixed[mpsCmp]:
			repaired = append(repaired, at)
		default:
			return 0, false, errors.New("MPS matrix initializer: mixed family immediates")
		}
	}
	if len(original)+len(repaired) != 1 {
		return 0, false, fmt.Errorf("MISSING/unsupported: expected one MPSNDArray initializer context; found original=%d, repaired=%d", len(original), len(repaired))
	}
	if len(original) == 1 {
		return original[0], false, nil
	}
	return repaired[0], true, nil
}

// mpsText is text_section: the UUID and the __text section of the native x86_64 image at ADDRESS, which has exactly
// one of each, its __text inside its one __TEXT, and load commands that fill sizeofcmds.
func (x *X86) mpsText(address uint64) (uuid []byte, code [2]uint64, err error) {
	fail := func(what string) ([]byte, [2]uint64, error) { return nil, code, errors.New(what) }
	header, err := x.read(address, 32)
	if err != nil {
		return nil, code, err
	}
	if le.Uint32(header) != 0xfeedfacf || le.Uint32(header[4:]) != 0x1000007 {
		return fail("MPS matrix initializer: expected native x86_64 Mach-O")
	}
	count, size := le.Uint32(header[16:]), uint64(le.Uint32(header[20:]))
	if count > 4096 || size > 16<<20 {
		return fail("MPS matrix initializer: invalid load-command bounds")
	}
	commands, err := x.read(address+32, size)
	if err != nil {
		return nil, code, err
	}
	var uuids [][]byte
	var texts, codes [][2]uint64
	at := uint64(0)
	for range count {
		if at+8 > size {
			return fail("MPS matrix initializer: truncated load command")
		}
		n := uint64(le.Uint32(commands[at+4:]))
		if n < 8 || at+n > size {
			return fail("MPS matrix initializer: malformed load command")
		}
		switch c := commands[at : at+n]; le.Uint32(c) {
		case 0x1b:
			if n != 24 {
				return fail("MPS matrix initializer: malformed UUID")
			}
			uuids = append(uuids, c[8:24])
		case 0x19:
			if n < 72 {
				return fail("MPS matrix initializer: malformed segment")
			}
			if name16(c[8:24]) != "__TEXT" {
				break
			}
			texts = append(texts, [2]uint64{le.Uint64(c[24:]), le.Uint64(c[32:])})
			end := 72 + uint64(le.Uint32(c[64:]))*80
			if end > n {
				return fail("MPS matrix initializer: malformed segment")
			}
			for row := uint64(72); row < end; row += 80 {
				if name16(c[row:row+16]) == "__text" {
					codes = append(codes, [2]uint64{le.Uint64(c[row+32:]), le.Uint64(c[row+40:])})
				}
			}
		}
		at += n
	}
	if at != size || len(uuids) != 1 || len(texts) != 1 || texts[0][0] != address || len(codes) != 1 ||
		codes[0][0] < texts[0][0] || codes[0][0]+codes[0][1] > texts[0][0]+texts[0][1] {
		return fail("MISSING/unsupported: MPSNDArray UUID/__TEXT/__text layout")
	}
	return uuids[0], codes[0], nil
}

// cstringAt says the string NAME, with its NUL, is what the pointer at ADDRESS points to.
func (x *X86) cstringAt(address uint64, name string) (bool, error) {
	at, err := x.pointer(address)
	if err != nil {
		return false, err
	}
	b, err := x.read(at, uint64(len(name)+1))
	return err == nil && string(b) == name+"\x00", err
}

// MPSMatrix lets MPSNDArray's matrix multiplication build its native MPSMatrix fallback for the HD 4000's device
// family 25 (metal-fixes mps-plan); an empty plan when the cache has the repair already.
func (x *X86) MPSMatrix() (*Plan, error) {
	return x.plan(mpsImage, func(address uint64) ([]site, error) {
		uuid, text, err := x.mpsText(address)
		if err != nil {
			return nil, err
		}
		code, err := x.read(text[0], text[1])
		var offset int
		var repaired bool
		if err == nil {
			offset, repaired, err = mpsContext(code)
		}
		if err != nil {
			return nil, fmt.Errorf("%v (MPSNDArray %X)", err, uuid)
		}
		location := text[0] + uint64(offset)
		before := code[offset : offset+len(mpsOriginal)]
		if ok, err := x.cstringAt(ripTarget(before, location, mpsSelRef), mpsSelector); err != nil || !ok {
			return nil, cmp.Or(err, errors.New("MISSING/unsupported: MPSNDArray initializer selector differs"))
		}
		// the class reference's class, its read-only data (flag bits off) and the name in that
		class, err := x.pointer(ripTarget(before, location, mpsClassRef))
		if err != nil {
			return nil, err
		}
		ro, err := x.pointer(class + 32)
		if err != nil {
			return nil, err
		}
		if ok, err := x.cstringAt((ro&0x00007ffffffffff8)+24, mpsClass); err != nil || !ok {
			return nil, cmp.Or(err, errors.New("MISSING/unsupported: MPSNDArray initializer class differs"))
		}
		if repaired {
			return nil, nil
		}
		after := bytes.Clone(before)
		after[mpsAdd], after[mpsCmp] = mpsFixed[mpsAdd], mpsFixed[mpsCmp]
		return []site{{location, before, after, "initialize native MPSMatrix fallback for Intel device family 25"}}, nil
	})
}

// Audio: tools/audiomxd-fix/src/audio_no_console.py.
const (
	audioImage    = "/System/Library/PrivateFrameworks/AudioAccessoryServices.framework/Versions/A/AudioAccessoryServices"
	audioSelector = "_handleServerDied"
)

var (
	audioNop = unhex("660f1f440000") // a six-byte NOP
	// movq SELREF(%rip),%rsi; movq %reg,%rdi; callq *GOT(%rip) (or its repair)
	audioSend = mustShape("48 8b 35 ?? ?? ?? ?? ?? 89 ?? ?? ?? ?? ?? ?? ??")
	// cmpl $0x0,disp8(%rbp); je rel32: the console uid compared with zero
	audioZero = mustShape("83 7d ?? 00 0f 84 ?? ?? ?? ??")
)

// audioSends accepts what audioSend's wildcards leave open: REX.W or REX.WR, a move into %rdi, and an indirect call or
// the repair's NOP.
func audioSends(at []byte) bool {
	return (at[7] == 0x48 || at[7] == 0x4c) && at[9]&0xc7 == 0xc7 && (at[10] == 0xff && at[11] == 0x15 || bytes.Equal(at[10:16], audioNop))
}

// AudioNoConsole keeps AudioAccessoryServices from broadcasting that its server died when no console user exists:
// the one _handleServerDied message send that a zero check of the console uid branches to becomes a NOP
// (audiomxd-fix plan). The other paths that send it stay. An empty plan when the cache has the repair already.
func (x *X86) AudioNoConsole() (*Plan, error) {
	return x.plan(audioImage, func(base uint64) ([]site, error) {
		if h, err := x.read(base, 32); err != nil || le.Uint32(h) != 0xfeedfacf || le.Uint32(h[4:]) != 0x1000007 {
			return nil, cmp.Or(err, errors.New("expected native x86_64 AudioAccessoryServices"))
		}
		_, sections, uuid, err := x.layout(base)
		if err != nil {
			return nil, err
		}
		if uuid == nil {
			return nil, errors.New("MISSING/unsupported: AudioAccessoryServices UUID, __TEXT or __text layout")
		}
		text := sections["__text"]
		code, err := x.read(text[0], text[1])
		if err != nil {
			return nil, err
		}
		targets := map[uint64]bool{}
		for _, at := range audioZero.matches(code, nil) {
			targets[ripTarget(code[at:], text[0]+uint64(at), 6)] = true
		}
		var sites []site
		for _, at := range audioSend.matches(code, audioSends) {
			address := text[0] + uint64(at)
			// a reference that leads nowhere readable is not this call
			if ok, _ := x.cstringAt(ripTarget(code[at:], address, 3), audioSelector); ok && targets[address] {
				sites = append(sites, site{address + 10, code[at+10 : at+16], audioNop, "do not broadcast server death when no console user exists"})
			}
		}
		if len(sites) != 1 {
			return nil, fmt.Errorf("MISSING/unsupported: AudioAccessoryServices %X: expected one no-console _handleServerDied call, found %d", uuid, len(sites))
		}
		if bytes.Equal(sites[0].before, audioNop) {
			return nil, nil
		}
		return sites, nil
	})
}
