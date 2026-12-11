package cryptex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"github.com/lythka/hao/internal/core/plist"
)

const (
	machoMagic64         = 0xFEEDFACF
	machoLCSegment64     = 0x19
	machoLCCodeSignature = 0x1D
)

type machoSlice struct {
	CPU, Sub uint32
	Data     []byte
}

type machoCmd struct {
	Cmd  uint32
	Off  int
	Size int
}

func machoSlices(data []byte) []machoSlice {
	if len(data) < 32 {
		return nil
	}
	magic := littleEndian.Uint32(data)
	if magic == machoMagic64 {
		return []machoSlice{{littleEndian.Uint32(data[4:]), littleEndian.Uint32(data[8:]), data}}
	}
	if magic != 0xBEBAFECA && magic != 0xBFBAFECA {
		return nil
	}
	wide := magic == 0xBFBAFECA
	n, size := uint64(bigEndian.Uint32(data[4:])), uint64(20)
	if wide {
		size = 32
	}
	if 8+n*size > uint64(len(data)) {
		return nil
	}
	out := make([]machoSlice, 0, n)
	for k := range n {
		e := data[8+k*size:]
		var off, ln uint64
		if wide {
			off, ln = bigEndian.Uint64(e[8:]), bigEndian.Uint64(e[16:])
		} else {
			off, ln = uint64(bigEndian.Uint32(e[8:])), uint64(bigEndian.Uint32(e[12:]))
		}
		if off+ln < off || off+ln > uint64(len(data)) {
			return nil
		}
		out = append(out, machoSlice{bigEndian.Uint32(e), bigEndian.Uint32(e[4:]), data[off : off+ln]})
	}
	return out
}

func machoCommands(mo []byte, what string) ([]machoCmd, error) {
	if len(mo) < 32 {
		return nil, fmt.Errorf("%s: truncated header", what)
	}
	ncmds, sizeofcmds := int(littleEndian.Uint32(mo[16:])), int(littleEndian.Uint32(mo[20:]))
	off, end := 32, 32+sizeofcmds
	if end > len(mo) || ncmds > sizeofcmds/8 {
		return nil, fmt.Errorf("%s: load commands overrun the file", what)
	}
	out := make([]machoCmd, 0, ncmds)
	for range ncmds {
		if off+8 > end {
			return nil, fmt.Errorf("%s: load command past sizeofcmds", what)
		}
		cmd, size := littleEndian.Uint32(mo[off:]), int(littleEndian.Uint32(mo[off+4:]))
		if size < 8 || off+size > end {
			return nil, fmt.Errorf("%s: bad cmdsize %d", what, size)
		}
		out = append(out, machoCmd{cmd, off, size})
		off += size
	}
	return out, nil
}

// A signed Mach-O's identity without the layout of its signature (the edit engine's signing.py code_identity): the
// sha256 over each slice's code outside the signature and, for a signed slice, the signature's identifier, flags, hash
// type, special slots, entitlements, DER entitlements and requirements. A file the overlays sign on one Mac has other
// signature bytes than the same file signed on another (the space codesign reserves, what it leaves there), so the
// rebuild's source inventory names this identity beside the sha256. This reads signatures only; it decides nothing
// about whose code a program is.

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

// CodeIdentity is the identity of the signed Mach-O DATA.
func CodeIdentity(data []byte) (string, error) {
	slices := machoSlices(data)
	if len(slices) == 0 {
		return "", errors.New("not a 64-bit Mach-O or universal file")
	}
	type part struct {
		name string
		code []byte
		sig  [][]byte // nil for an unsigned slice
	}
	parts := map[string]part{}
	for _, s := range slices {
		name := sliceName(s.CPU, s.Sub)
		image := bytes.Clone(s.Data)
		commands, err := machoCommands(image, name)
		if err != nil {
			return "", err
		}
		p := part{name: name}
		length := uint64(len(image))
		cut := length
		for _, c := range commands {
			if c.Cmd != machoLCCodeSignature || c.Size < 16 {
				continue
			}
			offset, size := uint64(littleEndian.Uint32(image[c.Off+8:])), uint64(littleEndian.Uint32(image[c.Off+12:]))
			if offset > length || size > length-offset {
				return "", fmt.Errorf("%s: the signature lies outside the slice", name)
			}
			if p.sig, err = signatureFields(name, image[offset:offset+size]); err != nil {
				return "", err
			}
			// the fields that only say how big the signature is do not count
			littleEndian.PutUint32(image[c.Off+12:], 0)
			cut = offset
			for _, seg := range commands {
				if seg.Cmd == machoLCSegment64 && seg.Size >= 56 && string(bytes.TrimRight(image[seg.Off+8:seg.Off+24], "\x00")) == "__LINKEDIT" {
					littleEndian.PutUint64(image[seg.Off+32:], 0) // vmsize
					littleEndian.PutUint64(image[seg.Off+48:], 0) // filesize
				}
			}
			break
		}
		p.code = image[:cut]
		parts[name] = p // a name used twice counts once, with its last slice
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
		} else if root, _, err := plist.ReadPlist(blob[8:]); err != nil {
			entitlements = blob[8:] // a malformed list compares by its bytes
		} else {
			sortPlist(root)
			if entitlements, err = plist.WritePlist(root, false); err != nil {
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
	case *plist.PlistDict:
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
	case *plist.PlistArray:
		for _, x := range t.Items {
			sortPlist(x)
		}
	}
}
