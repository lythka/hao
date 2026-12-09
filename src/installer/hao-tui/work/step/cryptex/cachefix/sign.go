package cachefix

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// A cache file's signature with 4 KiB code pages (cache_pages.py). Apple signs the x86_64 cache of RosettaOS with
// 16 KiB pages for Apple silicon; the x86_64 kernel registers only 4 KiB page signatures ("code signature registration
// for shared cache failed"). The cache's bytes stay; the signature is made again ad hoc in the form of the original:
// SHA-256, version 0x20400, empty requirements, empty CMS.

const (
	signPage  = 4096
	signAlign = 16384
)

var be = binary.BigEndian

var emptyRequirements = be.AppendUint32(be.AppendUint32(be.AppendUint32(nil, 0xFADE0C01), 12), 0)

type directory struct {
	limit     uint64
	ident     []byte
	flags     uint32
	execLimit uint64
	pageShift byte
}

// original reads the CodeDirectory of a cache whose first page is HEAD and whose signature is BLOB.
func original(head []byte, fileSize int64, blob []byte) (*directory, error) {
	if len(head) < 0x38 {
		return nil, errors.New("signature must be page aligned and end at EOF")
	}
	off, size := le.Uint64(head[0x28:]), le.Uint64(head[0x30:])
	if off == 0 || off+size != uint64(fileSize) || off%signPage != 0 || uint64(len(blob)) != size {
		return nil, errors.New("signature must be page aligned and end at EOF")
	}
	if len(blob) < 12 || be.Uint32(blob) != 0xFADE0CC0 {
		return nil, errors.New("unknown SuperBlob")
	}
	count := uint64(be.Uint32(blob[8:]))
	for k := range count {
		if 12+8*k+8 > uint64(len(blob)) {
			break
		}
		kind, o := be.Uint32(blob[12+8*k:]), uint64(be.Uint32(blob[16+8*k:]))
		if kind != 0 {
			continue
		}
		if o > uint64(len(blob)) || uint64(len(blob))-o < 88 {
			return nil, errors.New("unsupported CodeDirectory")
		}
		cd := blob[o:]
		limit := uint64(be.Uint32(cd[32:]))
		if be.Uint32(cd) != 0xFADE0C02 || cd[36] != 32 || cd[37] != 2 || be.Uint32(cd[8:]) != 0x20400 || limit != off {
			return nil, errors.New("unsupported CodeDirectory")
		}
		ident := cd[min(uint64(be.Uint32(cd[20:])), uint64(len(cd))):]
		if i := bytes.IndexByte(ident, 0); i >= 0 {
			ident = ident[:i]
		}
		return &directory{off, bytes.Clone(ident), be.Uint32(cd[12:]), be.Uint64(cd[72:]), cd[39]}, nil
	}
	return nil, errors.New("no CodeDirectory")
}

// Resign signs the cache file at PATH again with 4 KiB pages and says whether it wrote. A file that has them already
// is left alone unless FORCE: after an edit the hashes must be made again.
func Resign(path string, force bool) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	head := make([]byte, signPage)
	if n, _ := io.ReadFull(f, head); n < 0x38 {
		return false, errors.New("signature must be page aligned and end at EOF")
	} else {
		head = head[:n]
	}
	off, size := le.Uint64(head[0x28:]), le.Uint64(head[0x30:])
	var tail []byte
	if off < uint64(st.Size()) && size <= uint64(st.Size())-off {
		tail = make([]byte, size)
		if _, err := f.ReadAt(tail, int64(off)); err != nil {
			return false, err
		}
	}
	d, err := original(head, st.Size(), tail)
	if err != nil {
		return false, err
	}
	if d.pageShift == 12 && !force {
		return false, nil
	}
	ident := append(d.ident, 0)
	hashes := uint64(88 + len(ident) + 2*32)
	pages := d.limit / signPage
	cdSize := hashes + pages*32
	end := 36 + cdSize
	sigSize := (end + 20 + signAlign - 1) / signAlign * signAlign
	le.PutUint64(head[0x30:], sigSize) // codeSignatureSize is inside the first page, so it is hashed with its new value
	sig := make([]byte, sigSize)
	for i, v := range []uint64{0xFADE0CC0, end + 20, 3, 0, 36, 2, end, 0x10000, end + 12} {
		be.PutUint32(sig[4*i:], uint32(v))
	}
	cd := sig[36:]
	for i, v := range []uint64{0xFADE0C02, cdSize, 0x20400, uint64(d.flags), hashes, 88, 2, pages, d.limit} {
		be.PutUint32(cd[4*i:], uint32(v))
	}
	cd[36], cd[37], cd[38], cd[39] = 32, 2, 0, 12
	be.PutUint64(cd[72:], d.execLimit)
	copy(cd[88:], ident)
	requirements := sha256.Sum256(emptyRequirements)
	copy(cd[hashes-64:], requirements[:])
	buffer := make([]byte, 1<<24)
	for index := uint64(0); index < pages; {
		n := min(uint64(len(buffer)), d.limit-index*signPage)
		chunk := buffer[:n]
		if _, err := f.ReadAt(chunk, int64(index*signPage)); err != nil {
			return false, err
		}
		if index == 0 {
			copy(chunk, head)
		}
		for k := uint64(0); k < n; k += signPage {
			sum := sha256.Sum256(chunk[k:min(k+signPage, n)])
			copy(cd[hashes+index*32:], sum[:])
			index++
		}
	}
	copy(sig[end:], emptyRequirements)
	be.PutUint32(sig[end+12:], 0xFADE0B01)
	be.PutUint32(sig[end+16:], 8)
	if _, err := f.WriteAt(head, 0); err != nil {
		return false, err
	}
	if _, err := f.WriteAt(sig, int64(d.limit)); err != nil {
		return false, err
	}
	if err := f.Truncate(int64(d.limit + sigSize)); err != nil {
		return false, err
	}
	return true, f.Close()
}
