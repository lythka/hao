// Package bundle reads and writes hao's ssdstream1 image bundles (src/installer/ssdimg/streamfile.py) in pure Go:
// GPT geometry, read-only APFS space-manager allocation bitmaps, BLAKE2b-160 chunk hashes, and RFC 8878 raw/RLE zstd frames.
package bundle

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"unicode/utf16"
)

const (
	defaultSector = 512
	gptHeaderSize = 92
)

var (
	typeAPFS = [16]byte{0xef, 0x57, 0x34, 0x7c, 0x00, 0x00, 0xaa, 0x11, 0xaa, 0x11, 0x00, 0x30, 0x65, 0x43, 0xec, 0xac}
)

type readerFunc func(off, n int64) ([]byte, error)

type partition struct {
	index    int
	partType [16]byte
	guid     [16]byte
	firstLBA uint64
	lastLBA  uint64
	name     string
}

func (p partition) offset(sector int64) int64 { return int64(p.firstLBA) * sector }
func (p partition) size(sector int64) int64   { return int64(p.lastLBA-p.firstLBA+1) * sector }

type gptTable struct {
	sector      int64
	myLBA       uint64
	altLBA      uint64
	firstUsable uint64
	lastUsable  uint64
	diskGUID    [16]byte
	entriesLBA  uint64
	numEntries  uint32
	entrySize   uint32
	partitions  []partition
}

func parseGPT(read readerFunc, sector int64) (*gptTable, error) {
	hdr, err := read(sector, sector)
	if err != nil {
		return nil, err
	}
	if len(hdr) < gptHeaderSize || string(hdr[:8]) != "EFI PART" {
		return nil, errors.New("no GPT signature at LBA 1")
	}
	hdrSize := binary.LittleEndian.Uint32(hdr[12:16])
	if hdrSize < gptHeaderSize || int(hdrSize) > len(hdr) {
		return nil, errors.New("invalid GPT header size")
	}
	wantCRC := binary.LittleEndian.Uint32(hdr[16:20])
	chk := append([]byte(nil), hdr[:hdrSize]...)
	clear(chk[16:20])
	if crc32.ChecksumIEEE(chk) != wantCRC {
		return nil, errors.New("primary GPT header CRC mismatch")
	}
	g := &gptTable{
		sector:      sector,
		myLBA:       binary.LittleEndian.Uint64(hdr[24:32]),
		altLBA:      binary.LittleEndian.Uint64(hdr[32:40]),
		firstUsable: binary.LittleEndian.Uint64(hdr[40:48]),
		lastUsable:  binary.LittleEndian.Uint64(hdr[48:56]),
		entriesLBA:  binary.LittleEndian.Uint64(hdr[72:80]),
		numEntries:  binary.LittleEndian.Uint32(hdr[80:84]),
		entrySize:   binary.LittleEndian.Uint32(hdr[84:88]),
	}
	copy(g.diskGUID[:], hdr[56:72])
	entriesCRC := binary.LittleEndian.Uint32(hdr[88:92])
	if g.entrySize < 128 || g.numEntries == 0 || uint64(g.numEntries)*uint64(g.entrySize) > 16<<20 {
		return nil, errors.New("invalid GPT entry table geometry")
	}
	n := int64(g.numEntries) * int64(g.entrySize)
	raw, err := read(int64(g.entriesLBA)*sector, roundUp(n, sector))
	if err != nil {
		return nil, err
	}
	raw = raw[:n]
	if crc32.ChecksumIEEE(raw) != entriesCRC {
		return nil, errors.New("GPT partition entry array CRC mismatch")
	}
	var zeroType [16]byte
	for i := uint32(0); i < g.numEntries; i++ {
		off := int64(i) * int64(g.entrySize)
		ent := raw[off : off+int64(g.entrySize)]
		var pt [16]byte
		copy(pt[:], ent[:16])
		if pt == zeroType {
			continue
		}
		var p partition
		p.index = int(i) + 1
		p.partType = pt
		copy(p.guid[:], ent[16:32])
		p.firstLBA = binary.LittleEndian.Uint64(ent[32:40])
		p.lastLBA = binary.LittleEndian.Uint64(ent[40:48])
		p.name = decodeUTF16LE(ent[56:128])
		g.partitions = append(g.partitions, p)
	}
	return g, nil
}

func (g *gptTable) entriesSectors() uint64 {
	return uint64(roundUp(int64(g.numEntries)*int64(g.entrySize), g.sector) / g.sector)
}

func (g *gptTable) endLBA() uint64 {
	var end uint64
	for _, p := range g.partitions {
		if p.lastLBA+1 > end {
			end = p.lastLBA + 1
		}
	}
	return end
}

func (g *gptTable) minDiskSectors(align uint64) uint64 {
	total := g.endLBA() + g.entriesSectors() + 1
	if align <= 1 {
		return total
	}
	return ((total + align - 1) / align) * align
}

func (g *gptTable) guidString() string {
	b := g.diskGUID
	return fmt.Sprintf("%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X",
		binary.LittleEndian.Uint32(b[0:4]),
		binary.LittleEndian.Uint16(b[4:6]),
		binary.LittleEndian.Uint16(b[6:8]),
		b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15])
}

func decodeUTF16LE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		v := binary.LittleEndian.Uint16(b[i : i+2])
		if v == 0 {
			break
		}
		u = append(u, v)
	}
	return string(utf16.Decode(u))
}

func roundUp(n, align int64) int64 { return (n + align - 1) / align * align }
