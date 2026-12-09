package cryptex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// A signed Mach-O's identity without the layout of its signature (the edit engine's signing.py code_identity): the
// sha256 over each slice's code outside the signature and, for a signed slice, the signature's identifier, flags, hash
// type, special slots, entitlements, DER entitlements and requirements. A file the overlays sign on one Mac has other
// signature bytes than the same file signed on another (the space codesign reserves, what it leaves there), so the
// rebuild's source inventory names this identity beside the sha256. This reads signatures only; it decides nothing
// about whose code a program is.

type machSlice struct {
	cpu           uint32
	start, length uint64
	name          string
}

func sliceName(cpu, subtype uint32) string {
	name := fmt.Sprintf("%#x", cpu)
	switch cpu {
	case 0x1000007:
		name = "x86_64"
		if subtype&0xff == 8 {
			name += "h"
		}
	case 0x100000c:
		name = "arm64"
		if subtype&0xff == 2 {
			name += "e"
		}
	case 7:
		name = "i386"
	}
	return name
}

var errNotMachO = errors.New("not a Mach-O or universal file")

func machSlices(data []byte) ([]machSlice, error) {
	if len(data) < 8 {
		return nil, errors.New("not a Mach-O")
	}
	if m := string(data[:4]); m == "\xcf\xfa\xed\xfe" || m == "\xce\xfa\xed\xfe" {
		if len(data) < 28 {
			return nil, errNotMachO
		}
		return []machSlice{{littleEndian.Uint32(data[4:]), 0, uint64(len(data)), sliceName(littleEndian.Uint32(data[4:]), littleEndian.Uint32(data[8:]))}}, nil
	}
	magic, count := bigEndian.Uint32(data), uint64(bigEndian.Uint32(data[4:]))
	if magic != 0xcafebabe && magic != 0xcafebabf || count == 0 || count > 64 {
		return nil, errNotMachO
	}
	entry := uint64(20)
	if magic == 0xcafebabf {
		entry = 32
	}
	var out []machSlice
	for i := range count {
		at := 8 + i*entry
		if at+entry > uint64(len(data)) {
			return nil, errNotMachO
		}
		cpu, sub := bigEndian.Uint32(data[at:]), bigEndian.Uint32(data[at+4:])
		start, length := uint64(bigEndian.Uint32(data[at+8:])), uint64(bigEndian.Uint32(data[at+12:]))
		if entry == 32 {
			start, length = bigEndian.Uint64(data[at+8:]), bigEndian.Uint64(data[at+16:])
		}
		if start > uint64(len(data)) || length > uint64(len(data))-start || length < 28 {
			return nil, errors.New("universal slice past the end of the file")
		}
		out = append(out, machSlice{cpu, start, length, sliceName(cpu, sub)})
	}
	return out, nil
}

type loadCommand struct {
	cmd      uint32
	at, size uint64 // in the slice
}

func loadCommands(image []byte) ([]loadCommand, error) {
	at := uint64(28)
	if littleEndian.Uint32(image) == 0xfeedfacf {
		at = 32
	}
	var out []loadCommand
	for range littleEndian.Uint32(image[16:]) {
		if at+8 > uint64(len(image)) {
			return nil, errors.New("invalid load command")
		}
		cmd, size := littleEndian.Uint32(image[at:]), uint64(littleEndian.Uint32(image[at+4:]))
		if size < 8 || at+size > uint64(len(image)) {
			return nil, errors.New("invalid load command")
		}
		out = append(out, loadCommand{cmd, at, size})
		at += size
	}
	return out, nil
}

// CodeIdentity is the identity of the signed Mach-O DATA.
func CodeIdentity(data []byte) (string, error) {
	slices, err := machSlices(data)
	if err != nil {
		return "", err
	}
	type part struct {
		name string
		code []byte
		sig  [][]byte // nil for an unsigned slice
	}
	parts := map[string]part{}
	for _, s := range slices {
		image := bytes.Clone(data[s.start : s.start+s.length])
		commands, err := loadCommands(image)
		if err != nil {
			return "", err
		}
		p := part{name: s.name}
		cut := s.length
		for _, c := range commands {
			if c.cmd != 0x1d || c.size < 16 { // LC_CODE_SIGNATURE
				continue
			}
			offset, size := uint64(littleEndian.Uint32(image[c.at+8:])), uint64(littleEndian.Uint32(image[c.at+12:]))
			if offset > s.length || size > s.length-offset {
				return "", fmt.Errorf("%s: the signature lies outside the slice", s.name)
			}
			if p.sig, err = signatureFields(s.name, image[offset:offset+size]); err != nil {
				return "", err
			}
			// the fields that only say how big the signature is do not count
			littleEndian.PutUint32(image[c.at+12:], 0)
			cut = offset
			for _, seg := range commands {
				if seg.cmd == 0x19 && seg.size >= 56 && string(bytes.TrimRight(image[seg.at+8:seg.at+24], "\x00")) == "__LINKEDIT" {
					littleEndian.PutUint64(image[seg.at+32:], 0) // vmsize
					littleEndian.PutUint64(image[seg.at+48:], 0) // filesize
				}
			}
			break
		}
		p.code = image[:cut]
		parts[s.name] = p // a name used twice counts once, with its last slice
	}
	names := make([]string, 0, len(parts))
	for n := range parts {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	h.Write([]byte("code identity 1\n"))
	for _, n := range names {
		p := parts[n]
		fmt.Fprintf(h, "slice %s %d\n", n, len(p.code))
		h.Write(p.code)
		if p.sig == nil {
			h.Write([]byte("unsigned\n"))
			continue
		}
		for _, f := range p.sig {
			fmt.Fprintf(h, "%d:", len(f))
			h.Write(f)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// signatureFields are what of an embedded signature counts: identifier, flags, hash type, special slots,
// entitlements, DER entitlements, requirements; "-" for a blob that is not there.
func signatureFields(name string, sig []byte) ([][]byte, error) {
	if len(sig) < 12 || bigEndian.Uint32(sig) != 0xfade0cc0 {
		return nil, fmt.Errorf("%s: LC_CODE_SIGNATURE does not point at an embedded signature", name)
	}
	blobs := map[uint32][]byte{}
	for i := range uint64(bigEndian.Uint32(sig[8:])) {
		if 12+8*i+8 > uint64(len(sig)) {
			return nil, fmt.Errorf("%s: the signature's index is cut short", name)
		}
		slot, off := bigEndian.Uint32(sig[12+8*i:]), uint64(bigEndian.Uint32(sig[16+8*i:]))
		if off+8 > uint64(len(sig)) {
			return nil, fmt.Errorf("%s: a signature blob lies outside the signature", name)
		}
		length := uint64(bigEndian.Uint32(sig[off+4:]))
		if _, seen := blobs[slot]; !seen {
			blobs[slot] = sig[off:min(off+length, uint64(len(sig)))]
		}
	}
	cd, ok := blobs[0]
	if !ok {
		return nil, fmt.Errorf("%s: signature has no CodeDirectory", name)
	}
	if len(cd) < 44 || bigEndian.Uint32(cd) != 0xfade0c02 {
		return nil, errors.New("CodeDirectory slot does not hold a CodeDirectory")
	}
	flags, identAt, special := bigEndian.Uint32(cd[12:]), uint64(bigEndian.Uint32(cd[20:])), bigEndian.Uint32(cd[24:])
	if identAt > uint64(len(cd)) {
		return nil, fmt.Errorf("%s: the CodeDirectory's identifier lies outside it", name)
	}
	ident := cd[identAt:]
	end := bytes.IndexByte(ident, 0)
	if end < 0 {
		return nil, fmt.Errorf("%s: the CodeDirectory's identifier does not end", name)
	}
	// the CDHash is not part of the identity: it hashes the load commands, which carry the signature's size
	dash := []byte("-")
	entitlements := dash
	if blob, ok := blobs[5]; ok {
		if len(blob) < 8 {
			entitlements = nil
		} else if root, _, err := patch.ReadPlist(blob[8:]); err != nil {
			entitlements = blob[8:] // a malformed list compares by its bytes
		} else {
			sortPlist(root)
			if entitlements, err = patch.WritePlist(root, false); err != nil {
				return nil, err
			}
		}
	}
	or := func(slot uint32) []byte {
		if b := blobs[slot]; len(b) > 0 {
			return b
		}
		return dash
	}
	return [][]byte{bytes.ToValidUTF8(ident[:end], []byte("�")), fmt.Append(nil, flags), fmt.Append(nil, cd[37]), fmt.Append(nil, special),
		entitlements, or(7), or(2)}, nil
}

// sortPlist puts every dictionary's keys in order, as plistlib writes them with sort_keys.
func sortPlist(v any) {
	switch t := v.(type) {
	case *patch.PlistDict:
		order := make([]int, len(t.Keys))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(a, b int) bool { return t.Keys[order[a]] < t.Keys[order[b]] })
		keys, values := make([]string, len(order)), make([]any, len(order))
		for i, k := range order {
			keys[i], values[i] = t.Keys[k], t.Values[k]
			sortPlist(values[i])
		}
		t.Keys, t.Values = keys, values
	case *patch.PlistArray:
		for _, x := range t.Items {
			sortPlist(x)
		}
	}
}
