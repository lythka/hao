package identity

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

// The readers of native_identities.py, each with its own rules: they decide what gets an identity, so they are ported
// as they are and share nothing with a reader that follows another rule.

const (
	cpuX8664     = 0x01000007
	csAdhoc      = 0x2
	piece        = 64
	maxCommands  = 1 << 20
	maxSignature = 1 << 24
	maxDepth     = 32
)

var (
	le       = binary.LittleEndian
	be       = binary.BigEndian
	magic64  = []byte{0xcf, 0xfa, 0xed, 0xfe}
	fat32    = []byte{0xca, 0xfe, 0xba, 0xbe}
	fat64    = []byte{0xca, 0xfe, 0xba, 0xbf}
	sbMagic  = []byte{0xfa, 0xde, 0x0c, 0xc0}
	emptyCMS = []byte{0xfa, 0xde, 0x0b, 0x01, 0, 0, 0, 8}
	// LOAD, LOAD_WEAK, REEXPORT, LAZY_LOAD, LOAD_UPWARD
	dylibCommands = []uint32{0xc, 0x80000018, 0x8000001f, 0x20, 0x80000023}
	sliceMagic    = []byte("haoslice")
	// the kernel's preference among CodeDirectories, by hash type
	rank = map[byte]int{1: 1, 3: 2, 2: 3, 4: 4}
)

var errFormat = errors.New("not readable")

func hashOf(hashType byte, data []byte) []byte {
	switch hashType {
	case 1:
		h := sha1.Sum(data)
		return h[:]
	case 2, 3:
		h := sha256.Sum256(data)
		return h[:]
	case 4:
		h := sha512.Sum384(data)
		return h[:]
	}
	return nil
}

func sha256hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// sub is data[from:to] as Python slices it: cut to the data, empty when from is past to.
func sub(data []byte, from, to uint64) []byte {
	n := uint64(len(data))
	from, to = min(from, n), min(to, n)
	if from >= to {
		return nil
	}
	return data[from:to]
}

// place is one slice of a file.
type place struct {
	cpu          int32
	offset, size uint64
}

// headSlices lists the slices the head of a fat file names; an error for a table that is cut short.
func headSlices(head []byte) ([]place, error) {
	wide := bytes.Equal(head[:4], fat64)
	if len(head) < 8 {
		return nil, errFormat
	}
	count := int(be.Uint32(head[4:]))
	if count > 32 {
		return nil, nil
	}
	var out []place
	for k := range count {
		if wide {
			e := 8 + 32*k
			if e+24 > len(head) {
				return nil, errFormat
			}
			out = append(out, place{int32(be.Uint32(head[e:])), be.Uint64(head[e+8:]), be.Uint64(head[e+16:])})
		} else {
			e := 8 + 20*k
			if e+16 > len(head) {
				return nil, errFormat
			}
			out = append(out, place{int32(be.Uint32(head[e:])), uint64(be.Uint32(head[e+8:])), uint64(be.Uint32(head[e+12:]))})
		}
	}
	return out, nil
}

// span is one slice's bytes read on demand: a range comes from the loaded prefix (the header and load commands) or
// from the file, so a signature costs the header, the load commands and the signature blob, not the whole file.
type span struct {
	file   io.ReaderAt // nil: all of the slice is in prefix
	offset uint64
	size   uint64
	prefix []byte
	err    error
}

func newSpan(file io.ReaderAt, length, offset, size uint64, prefix uint64) *span {
	s := &span{file: file, offset: offset}
	if offset < length {
		end := offset + size
		if end < offset || end > length {
			end = length
		}
		s.size = end - offset
	}
	s.prefix = s.read(0, min(prefix, s.size))
	return s
}

func spanOf(data []byte, offset, size uint64) *span {
	end := offset + size
	if end < offset {
		end = ^uint64(0)
	}
	b := sub(data, offset, end)
	return &span{prefix: b, size: uint64(len(b))}
}

func (s *span) read(start, stop uint64) []byte {
	start, stop = min(start, s.size), min(stop, s.size)
	if stop <= start {
		return nil
	}
	b := make([]byte, stop-start)
	n, err := s.file.ReadAt(b, int64(s.offset+start))
	if err != nil && err != io.EOF {
		s.err = err
	}
	return b[:n]
}

func (s *span) get(start, stop uint64) []byte {
	if stop <= uint64(len(s.prefix)) || s.file == nil {
		return sub(s.prefix, start, stop)
	}
	return s.read(start, stop)
}

// load keeps [0, stop) in memory: the load commands, read once.
func (s *span) load(stop uint64) {
	if s.file != nil && stop > uint64(len(s.prefix)) {
		s.prefix = s.read(0, stop)
	}
}

// signature is what a slice's signature says, from the CodeDirectory the kernel prefers.
type signature struct {
	filetype   uint32
	adhoc      bool
	cdhash     string // 40 hex digits
	identifier string // the bytes as they are; shown() for a person
	limit      uint32
}

// shown is the identifier as Python decodes it for a message or the record.
func (s *signature) shown() string { return shownText(s.identifier) }

func shownText(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string(bytes.ToValidUTF8([]byte(s), []byte("�")))
}

// sliceSignature reads a 64-bit slice's header, load commands and LC_CODE_SIGNATURE blob only; nil if the slice is
// unsigned, unsupported or malformed in any way.
func sliceSignature(s *span) *signature {
	if s.size < 32 || !bytes.Equal(s.get(0, 4), magic64) {
		return nil
	}
	head := s.get(12, 24)
	if len(head) < 12 {
		return nil
	}
	filetype, count, commands := le.Uint32(head), uint64(le.Uint32(head[4:])), uint64(le.Uint32(head[8:]))
	if commands > maxCommands || 32+commands > s.size || count > commands/8 {
		return nil
	}
	s.load(32 + commands)
	at := uint64(32)
	var blob []byte
	seen := false
	for range count {
		c := s.get(at, at+8)
		if len(c) < 8 {
			return nil
		}
		command, length := le.Uint32(c), uint64(le.Uint32(c[4:]))
		if length < 8 || at+length > 32+commands {
			return nil
		}
		if command == 0x1d { // LC_CODE_SIGNATURE (one: a second makes it unreadable)
			if seen {
				return nil
			}
			seen = true
			c = s.get(at+8, at+16)
			if len(c) < 8 {
				return nil
			}
			dataoff, datasize := uint64(le.Uint32(c)), uint64(le.Uint32(c[4:]))
			if datasize > maxSignature || dataoff+datasize > s.size {
				return nil
			}
			blob = s.get(dataoff, dataoff+datasize)
		}
		at += length
	}
	if s.err != nil || len(blob) < 12 || !bytes.Equal(blob[:4], sbMagic) {
		return nil
	}
	n := uint64(len(blob))
	blobs := uint64(be.Uint32(blob[8:]))
	if blobs > 64 || 12+8*blobs > n {
		return nil
	}
	var best []byte
	cms := false
	for k := range blobs {
		kind, off := be.Uint32(blob[12+8*k:]), uint64(be.Uint32(blob[12+8*k+4:]))
		if off+8 > n {
			return nil
		}
		magic, length := be.Uint32(blob[off:]), uint64(be.Uint32(blob[off+4:]))
		if off+length > n {
			return nil
		}
		if kind == 0x10000 && length > 8 {
			cms = true
		}
		if magic == 0xfade0c02 {
			cd := blob[off : off+length]
			if len(cd) < 38 {
				return nil
			}
			if rank[cd[37]] != 0 && (best == nil || rank[cd[37]] > rank[best[37]]) {
				best = cd
			}
		}
	}
	if best == nil {
		return nil
	}
	flags, ident := be.Uint32(best[12:]), uint64(be.Uint32(best[20:]))
	if ident > uint64(len(best)) {
		return nil
	}
	end := bytes.IndexByte(best[ident:], 0)
	if end < 0 {
		return nil
	}
	return &signature{filetype: filetype, adhoc: flags&csAdhoc != 0 || !cms, cdhash: hex.EncodeToString(hashOf(best[37], best))[:40],
		identifier: string(best[ident:][:end]), limit: be.Uint32(best[32:])}
}

// found is a file's x86_64 slice: its signature (nil: none readable) and its place. ok is false when the file has no
// one x86_64 slice to read: not a Mach-O, none, two, or unreadable.
type found struct {
	sig          *signature
	offset, size uint64
	ok           bool
}

// x8664Signature reads the fat header, the x86_64 slice's Mach-O header and load commands and its signature blob,
// nothing else.
func x8664Signature(root *os.Root, name string) found {
	f, err := root.Open(name)
	if err != nil {
		return found{}
	}
	defer f.Close()
	head := make([]byte, 4096)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return found{}
	}
	head = head[:n]
	if n < 4 || !bytes.Equal(head[:4], magic64) && !bytes.Equal(head[:4], fat32) && !bytes.Equal(head[:4], fat64) {
		return found{}
	}
	st, err := f.Stat()
	if err != nil {
		return found{}
	}
	length := uint64(st.Size())
	var places []place
	if bytes.Equal(head[:4], magic64) {
		if n < 8 {
			return found{}
		}
		places = []place{{int32(le.Uint32(head[4:])), 0, length}}
	} else if places, err = headSlices(head); err != nil { // a fat header (at most 32 entries) fits in 4 KiB
		return found{}
	}
	var matches []place
	for _, p := range places {
		if p.cpu == cpuX8664 {
			matches = append(matches, p)
		}
	}
	if len(matches) != 1 {
		return found{} // none; or two x86_64 slices: ambiguous, never enrolled
	}
	s := newSpan(f, length, matches[0].offset, matches[0].size, 4096)
	sig := sliceSignature(s)
	if s.err != nil {
		return found{}
	}
	return found{sig, matches[0].offset, matches[0].size, true}
}

// sliceBytes reads the x86_64 slice's bytes, data[offset:offset+size] of the whole file.
func sliceBytes(root *os.Root, name string, at found) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s := newSpan(f, uint64(st.Size()), at.offset, at.size, 0)
	b := s.read(0, s.size)
	return b, s.err
}

type command struct {
	cmd        uint32
	at, length uint64
}

// commands lists a thin 64-bit slice's load commands, every one inside sizeofcmds.
func commands(data []byte) ([]command, error) {
	if len(data) < 32 || !bytes.Equal(data[:4], magic64) {
		return nil, errors.New("not a 64-bit Mach-O slice")
	}
	count, end := le.Uint32(data[16:]), 32+uint64(le.Uint32(data[20:]))
	if end > uint64(len(data)) {
		return nil, errors.New("load commands run past the slice")
	}
	var out []command
	at := uint64(32)
	for range count {
		if at+8 > end {
			return nil, errors.New("load commands run past sizeofcmds")
		}
		cmd, length := le.Uint32(data[at:]), uint64(le.Uint32(data[at+4:]))
		if length < 8 || length%8 != 0 || at+length > end {
			return nil, errors.New("bad load command")
		}
		out = append(out, command{cmd, at, length})
		at += length
	}
	return out, nil
}

// lib is one library a slice loads: a load that changes kind (weak, re-export, upward) counts as another library.
type lib struct {
	cmd  uint32
	path string
}

func compareLibs(a, b lib) int {
	if a.cmd != b.cmd {
		if a.cmd < b.cmd {
			return -1
		}
		return 1
	}
	return bytes.Compare([]byte(a.path), []byte(b.path))
}

// dylibs lists the library paths a thin 64-bit slice's load commands name, sorted.
func dylibs(data []byte) ([]lib, error) {
	cmds, err := commands(data)
	if err != nil {
		return nil, err
	}
	var out []lib
	for _, c := range cmds {
		if !slices.Contains(dylibCommands, c.cmd) {
			continue
		}
		if c.length < 24 {
			return nil, errors.New("bad dylib load command")
		}
		name := uint64(le.Uint32(data[c.at+8:]))
		if name < 24 || name >= c.length {
			return nil, errors.New("bad dylib load command")
		}
		text := data[c.at+name : c.at+c.length]
		end := bytes.IndexByte(text, 0)
		if end < 0 {
			return nil, errors.New("bad dylib load command")
		}
		if !utf8.Valid(text[:end]) {
			return nil, errors.New("a library path is not text")
		}
		out = append(out, lib{c.cmd, string(text[:end])})
	}
	slices.SortFunc(out, compareLibs)
	return out, nil
}

func trimmed(b []byte) string { return string(bytes.TrimRight(b, "\x00")) }

// contentDigest is the sha256 of a slice's bytes up to its code signature, with the fields signing rewrites zeroed
// (the signature's size, __LINKEDIT's sizes): the same for the unsigned edit output and for it signed ad hoc by any
// codesign.
func contentDigest(data []byte) (string, error) {
	data = bytes.Clone(data)
	cmds, err := commands(data)
	if err != nil {
		return "", err
	}
	dataoff := int64(-1)
	for _, c := range cmds {
		// As the Python, the fields are taken where the command begins, whatever its length says.
		if c.cmd == 0x1d {
			if c.at+16 > uint64(len(data)) {
				return "", errors.New("bad load command")
			}
			dataoff = int64(le.Uint32(data[c.at+8:]))
			le.PutUint32(data[c.at+12:], 0)
		} else if c.cmd == 0x19 && trimmed(sub(data, c.at+8, c.at+24)) == "__LINKEDIT" {
			if c.at+56 > uint64(len(data)) {
				return "", errors.New("bad load command")
			}
			le.PutUint64(data[c.at+32:], 0) // vmsize
			le.PutUint64(data[c.at+48:], 0) // filesize
		}
	}
	if dataoff < 0 || dataoff > int64(len(data)) {
		return "", errors.New("no code signature")
	}
	return sha256hex(data[:dataoff]), nil
}

// sameProgram says whether at least 90% of the reference's signed bytes after the load commands, compared in 64-byte
// pieces at the same offsets, are unchanged, and how many. The Mach-O header and load commands are left out:
// re-signing rewrites them, and an inserted load command takes the padding after them.
func sameProgram(observed, reference []byte, limit uint32) (bool, string, error) {
	if len(observed) < 24 || len(reference) < 24 {
		return false, "", errors.New("a slice is cut short")
	}
	end := int64(min(uint64(limit), uint64(len(reference))))
	start := 32 + int64(max(le.Uint32(observed[20:]), le.Uint32(reference[20:])))
	start = (start + piece - 1) / piece * piece
	pieces := int64(1)
	if end > start {
		pieces = max(1, (end-start+piece-1)/piece)
	}
	same := int64(0)
	for at := start; at < end; at += piece {
		to := uint64(min(at+piece, end))
		if bytes.Equal(sub(observed, uint64(at), to), sub(reference, uint64(at), to)) {
			same++
		}
	}
	return same*10 >= pieces*9, fmt.Sprintf("%d/%d", same, pieces), nil
}

// archSlice gives the place of DATA's first slice of ARCH (cputype and cpusubtype, capability bits aside).
func archSlice(data []byte, arch string) (offset, size uint64, ok bool) {
	want := armArchs[arch]
	if len(data) < 8 || !bytes.Equal(data[:4], fat32) {
		return 0, 0, false
	}
	for k := range min(int(be.Uint32(data[4:])), 32) {
		e := 8 + 20*k
		if e+16 > len(data) {
			return 0, 0, false
		}
		if be.Uint32(data[e:]) == want[0] && be.Uint32(data[e+4:])&0x00ffffff == want[1] {
			return uint64(be.Uint32(data[e+8:])), uint64(be.Uint32(data[e+12:])), true
		}
	}
	return 0, 0, false
}

// sliceRecord reads the 32-byte __TEXT,__hao_slice section of a hao stub (a thin x86_64 slice); nil without one.
func sliceRecord(data []byte) ([]byte, error) {
	cmds, err := commands(data)
	if err != nil {
		return nil, err
	}
	for _, c := range cmds {
		if c.cmd != 0x19 || c.length < 72 {
			continue
		}
		count := uint64(le.Uint32(data[c.at+64:]))
		if 72+80*count > c.length {
			return nil, errors.New("bad load command")
		}
		for k := range count {
			s := data[c.at+72+80*k:]
			if trimmed(s[:16]) == "__hao_slice" && trimmed(s[16:32]) == "__TEXT" {
				size, offset := le.Uint64(s[40:]), uint64(le.Uint32(s[48:]))
				if size != 32 {
					return nil, nil
				}
				return sub(data, offset, offset+32), nil
			}
		}
	}
	return nil, nil
}

// contentsOf gives the bundle Contents folder of a bundle's main executable (X.app/Contents/MacOS/NAME).
func contentsOf(rel string) (string, bool) {
	parts := splitPath(rel)
	if len(parts) >= 4 && parts[len(parts)-2] == "MacOS" && parts[len(parts)-3] == "Contents" {
		return joinPath(parts[:len(parts)-2]), true
	}
	return "", false
}

func signatureCommand(data []byte) (uint64, error) {
	cmds, err := commands(data)
	if err != nil {
		return 0, err
	}
	var at []uint64
	for _, c := range cmds {
		if c.cmd == 0x1d {
			at = append(at, c.at)
		}
	}
	if len(at) != 1 || at[0]+16 > uint64(len(data)) {
		return 0, errors.New("not one LC_CODE_SIGNATURE")
	}
	return at[0], nil
}

// specialSlots gives the special slots of a slice's first SHA-256 CodeDirectory, by slot.
func specialSlots(data []byte) (map[uint32][]byte, error) {
	at, err := signatureCommand(data)
	if err != nil {
		return nil, err
	}
	dataoff, datasize := uint64(le.Uint32(data[at+8:])), uint64(le.Uint32(data[at+12:]))
	blob := sub(data, dataoff, dataoff+datasize)
	n := uint64(len(blob))
	if n < 12 || 12+8*uint64(be.Uint32(blob[8:])) > n {
		return nil, errors.New("no SHA-256 CodeDirectory")
	}
	for k := range uint64(be.Uint32(blob[8:])) {
		off := uint64(be.Uint32(blob[12+8*k+4:]))
		if off+4 > n {
			return nil, errors.New("no SHA-256 CodeDirectory")
		}
		if be.Uint32(blob[off:]) != 0xfade0c02 {
			continue
		}
		if off+38 > n {
			return nil, errors.New("no SHA-256 CodeDirectory")
		}
		if blob[off+37] != 2 {
			continue
		}
		cd := sub(blob, off, off+uint64(be.Uint32(blob[off+4:])))
		if len(cd) < 40 {
			return nil, errors.New("no SHA-256 CodeDirectory")
		}
		hashOffset, count := uint64(be.Uint32(cd[16:])), uint64(be.Uint32(cd[24:]))
		if hashOffset < 32*count || hashOffset > uint64(len(cd)) {
			return nil, errors.New("a CodeDirectory's special slots run past it")
		}
		out := map[uint32][]byte{}
		for i := uint64(1); i <= count; i++ {
			out[uint32(i)] = cd[hashOffset-32*i:][:32]
		}
		return out, nil
	}
	return nil, errors.New("no SHA-256 CodeDirectory")
}

func splitPath(rel string) []string { return strings.Split(rel, "/") }

func joinPath(parts []string) string { return strings.Join(parts, "/") }
