package kit

import (
	"bytes"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"howett.net/plist"
)

// codeIdentity compares the fields in signing.py's code identity. Codesign
// can reserve different amounts of space for an otherwise identical signature.
func codeIdentity(b []byte) (string, error) {
	if len(b) < 8 {
		return "", errors.New("truncated Mach-O")
	}
	be := binary.BigEndian
	images := map[string][]byte{}
	add := func(image []byte) error {
		if len(image) < 28 {
			return errors.New("truncated slice")
		}
		cpu, sub := binary.LittleEndian.Uint32(image[4:]), binary.LittleEndian.Uint32(image[8:])
		name := fmt.Sprintf("0x%x", cpu)
		switch cpu {
		case 7:
			name = "i386"
		case 0x1000007:
			name = "x86_64"
			if sub&255 == 8 {
				name += "h"
			}
		case 0x100000c:
			name = "arm64"
			if sub&255 == 2 {
				name += "e"
			}
		}
		if _, ok := images[name]; ok {
			return fmt.Errorf("duplicate slice %s", name)
		}
		images[name] = image
		return nil
	}
	magic := be.Uint32(b)
	if magic == 0xcafebabe || magic == 0xcafebabf {
		n := int(be.Uint32(b[4:]))
		width := 20
		if magic == 0xcafebabf {
			width = 32
		}
		if n < 1 || n > 64 || n > (len(b)-8)/width {
			return "", errors.New("invalid universal header")
		}
		for i := range n {
			a := b[8+i*width:]
			off, size := uint64(be.Uint32(a[8:])), uint64(be.Uint32(a[12:]))
			if width == 32 {
				off, size = be.Uint64(a[8:]), be.Uint64(a[16:])
			}
			if off > uint64(len(b)) || size > uint64(len(b))-off {
				return "", errors.New("slice outside file")
			}
			if err := add(b[off : off+size]); err != nil {
				return "", err
			}
		}
	} else if err := add(b); err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte("code identity 1\n"))
	for _, name := range slices.Sorted(maps.Keys(images)) {
		if err := hashSlice(h, name, images[name]); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashSlice(h hash.Hash, name string, b []byte) error {
	f, err := macho.NewFile(bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer f.Close()
	if f.ByteOrder != binary.LittleEndian {
		return errors.New("unsupported slice byte order")
	}
	code := bytes.Clone(b)
	cut := len(code)
	var signature []byte
	at := 28
	if f.Magic == macho.Magic64 {
		at = 32
	}
	var linkEdits []int
	for _, load := range f.Loads {
		raw := load.Raw()
		if len(raw) < 8 || at > len(b)-len(raw) {
			return errors.New("invalid load command")
		}
		switch binary.LittleEndian.Uint32(raw) {
		case 0x19:
			if len(raw) < 72 {
				return errors.New("short 64-bit segment")
			}
			if string(bytes.TrimRight(raw[8:24], "\x00")) == "__LINKEDIT" {
				linkEdits = append(linkEdits, at)
			}
		case 0x1d:
			if signature != nil || len(raw) < 16 {
				return errors.New("invalid code signature command")
			}
			off, size := int(binary.LittleEndian.Uint32(raw[8:])), int(binary.LittleEndian.Uint32(raw[12:]))
			if off > len(b) || size > len(b)-off {
				return errors.New("code signature outside slice")
			}
			clear(code[at+12 : at+16])
			cut = off
			signature = b[off : off+size]
		}
		at += len(raw)
	}
	if signature != nil {
		if cut < at {
			return errors.New("code signature overlaps load commands")
		}
		for _, at := range linkEdits {
			clear(code[at+32 : at+40])
			clear(code[at+48 : at+56])
		}
	}
	fmt.Fprintf(h, "slice %s %d\n", name, cut)
	h.Write(code[:cut])
	if signature == nil {
		h.Write([]byte("unsigned\n"))
		return nil
	}
	return hashSignature(h, signature)
}

func hashSignature(h hash.Hash, sig []byte) error {
	be := binary.BigEndian
	if len(sig) < 12 || be.Uint32(sig) != 0xfade0cc0 {
		return errors.New("missing embedded signature")
	}
	length := int(be.Uint32(sig[4:]))
	if length < 12 || length > len(sig) {
		return errors.New("invalid embedded signature size")
	}
	sig = sig[:length]
	n := int(be.Uint32(sig[8:]))
	if n > (len(sig)-12)/8 {
		return errors.New("invalid signature slot count")
	}
	blobs := map[uint32][]byte{}
	for i := range n {
		entry := sig[12+8*i:]
		kind := be.Uint32(entry)
		off := int(be.Uint32(entry[4:]))
		if off > len(sig)-8 {
			return errors.New("invalid signature slot offset")
		}
		size := int(be.Uint32(sig[off+4:]))
		if size < 8 || size > len(sig)-off {
			return errors.New("invalid signature slot length")
		}
		if blobs[kind] == nil {
			blobs[kind] = sig[off : off+size]
		}
	}
	cd := blobs[0]
	if len(cd) < 38 || be.Uint32(cd) != 0xfade0c02 {
		return errors.New("missing CodeDirectory")
	}
	off := int(be.Uint32(cd[20:]))
	if off >= len(cd) {
		return errors.New("invalid signature identifier")
	}
	id, _, ok := bytes.Cut(cd[off:], []byte{0})
	if !ok {
		return errors.New("unterminated signature identifier")
	}
	fields := [][]byte{[]byte(strings.ToValidUTF8(string(id), "�")), []byte(strconv.FormatUint(uint64(be.Uint32(cd[12:])), 10)), []byte(strconv.Itoa(int(cd[37]))), []byte(strconv.FormatUint(uint64(be.Uint32(cd[24:])), 10))}
	ents := []byte("-")
	if b := blobs[5]; b != nil {
		ents = b[8:]
		var v any
		if _, err := plist.Unmarshal(ents, &v); err == nil {
			ents, err = patch.WritePlist(v, false)
			if err != nil {
				return err
			}
		}
	}
	fields = append(fields, ents)
	for _, slot := range []uint32{7, 2} {
		v := blobs[slot]
		if v == nil {
			v = []byte("-")
		}
		fields = append(fields, v)
	}
	for _, v := range fields {
		fmt.Fprintf(h, "%d:", len(v))
		h.Write(v)
	}
	return nil
}
