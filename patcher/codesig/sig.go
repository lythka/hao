package codesig

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"
)

// Signature blobs and slots (cs_blobs.h).
const (
	magicEmbeddedSignature = 0xFADE0CC0
	magicCodeDirectory     = 0xFADE0C02
	magicEntitlements      = 0xFADE7171
	magicRequirements      = 0xFADE0C01
	magicDEREntitlements   = 0xFADE7172
	magicLaunchConstraint  = 0xFADE8181

	slotCodeDirectory   = 0
	slotRequirements    = 2
	slotEntitlements    = 5
	slotDEREntitlements = 7

	// SlotInfo and SlotResources are the special slots a bundle's main executable binds: -1 the Info.plist, -3 the
	// resource seal.
	SlotInfo      = 1
	SlotResources = 3

	// CodeDirectory flags the tools read.
	CSRequireLV = 0x2000
	CSRuntime   = 0x10000

	csMaxBlob = 40 << 20 // xnu's CS_MAX_BLOB_SIZE

	// DLV and DyldEnv are the two entitlements the policy reads.
	DLV     = "com.apple.security.cs.disable-library-validation"
	DyldEnv = "com.apple.security.cs.allow-dyld-environment-variables"
)

// sealed lists the blobs a CodeDirectory seals in its special slots, with their magic: requirements, entitlements
// (XML and DER) and the four launch constraints.
var sealed = []struct{ slot, magic uint32 }{
	{slotRequirements, magicRequirements}, {slotEntitlements, magicEntitlements},
	{slotDEREntitlements, magicDEREntitlements}, {8, magicLaunchConstraint}, {9, magicLaunchConstraint},
	{10, magicLaunchConstraint}, {11, magicLaunchConstraint},
}

func sealedMagic(slot uint32) (uint32, bool) {
	for _, s := range sealed {
		if s.slot == slot {
			return s.magic, true
		}
	}
	return 0, false
}

// ConstraintSlots names the launch and library constraint slots.
var ConstraintSlots = map[uint32]string{8: "self", 9: "parent", 10: "responsible", 11: "library"}

func isCDSlot(typ uint32) bool { return typ == slotCodeDirectory || typ >= 0x1000 && typ < 0x1005 }

// hashRank is xnu's hashPriorities: SHA-1 < SHA-256/20 < SHA-256 < SHA-384.
var hashRank = map[uint8]int{1: 1, 3: 2, 2: 3, 4: 4}

// HashSize is the size of a CodeDirectory hash of HASHTYPE; 0 for an unknown type.
func HashSize(hashType uint8) int {
	switch hashType {
	case 1, 3:
		return 20
	case 2:
		return 32
	case 4:
		return 48
	}
	return 0
}

// Digest is the CodeDirectory hash of DATA for HASHTYPE.
func Digest(hashType uint8, data []byte) ([]byte, error) {
	switch hashType {
	case 1:
		s := sha1.Sum(data)
		return s[:], nil
	case 2:
		s := sha256.Sum256(data)
		return s[:], nil
	case 3:
		s := sha256.Sum256(data)
		return s[:20], nil
	case 4:
		s := sha512.Sum384(data)
		return s[:], nil
	}
	return nil, fmt.Errorf("unknown CodeDirectory hash type %d", hashType)
}

// SignatureRange gives the offset and size in the LC_CODE_SIGNATURE of a thin 64-bit Mach-O; ok is false without
// one. An error if the load commands are malformed, the command is too short, or there is more than one.
func SignatureRange(mo []byte) (off, size uint32, ok bool, err error) {
	for c, err := range LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return 0, 0, false, err
		}
		if c.Cmd == LCCodeSignature {
			if c.Size < 16 {
				return 0, 0, false, errors.New("Mach-O: short LC_CODE_SIGNATURE")
			}
			if ok {
				return 0, 0, false, errors.New("Mach-O: more than one LC_CODE_SIGNATURE")
			}
			off, size, ok = le.Uint32(mo[c.Off+8:]), le.Uint32(mo[c.Off+12:]), true
		}
	}
	return off, size, ok, nil
}

// Signature is what an embedded signature says, from the CodeDirectory hao itself uses.
type Signature struct {
	Length     uint32
	Flags      uint32
	Platform   uint8
	HashType   uint8
	HashSize   int
	PageShift  uint8
	HashOff    uint32
	NSpecial   uint32
	NCodeSlots uint32
	CodeLimit  uint64
	Ident      []byte
	Team       []byte            // nil without a Team ID
	CD         []byte            // the CodeDirectory's bytes
	CDHash     []byte            // 20 bytes
	Sealed     map[uint32][]byte // the sealed blobs by slot, headers included
	Ents       []byte            // the XML entitlements blob, header included, or nil
	DEREnts    []byte            // the DER entitlements blob, header included, or nil
	DLV        bool
}

func indexByte(b []byte, c byte, from uint32) int {
	if uint64(from) > uint64(len(b)) {
		return -1
	}
	i := bytes.IndexByte(b[from:], c)
	if i < 0 {
		return -1
	}
	return int(from) + i
}

// codeDirectory reads the fields of the CodeDirectory blob B, checked as src/libval.c cd_valid checks them.
func codeDirectory(b []byte) (*Signature, error) {
	if len(b) < 44 {
		return nil, errors.New("malformed CodeDirectory")
	}
	magic, length, version, flags := be.Uint32(b), be.Uint32(b[4:]), be.Uint32(b[8:]), be.Uint32(b[12:])
	hashOff, identOff, nspecial, ncode, limit := be.Uint32(b[16:]), be.Uint32(b[20:]), be.Uint32(b[24:]), be.Uint32(b[28:]), be.Uint32(b[32:])
	hashSize, hashType, platform, pageShift := b[36], b[37], b[38], b[39]
	var scatter, teamOff uint32
	var limit64 uint64
	if version >= 0x20100 && len(b) >= 48 {
		scatter = be.Uint32(b[44:])
	}
	if version >= 0x20200 && len(b) >= 52 {
		teamOff = be.Uint32(b[48:])
	}
	if version >= 0x20300 && len(b) >= 64 {
		limit64 = be.Uint64(b[56:])
	}
	if magic != magicCodeDirectory {
		return nil, errors.New("malformed CodeDirectory")
	}
	hs := HashSize(hashType)
	if hs == 0 || int(hashSize) != hs {
		return nil, fmt.Errorf("CodeDirectory hash type %d, size %d", hashType, hashSize)
	}
	if pageShift != 12 && pageShift != 14 {
		return nil, fmt.Errorf("CodeDirectory page size 2^%d", pageShift)
	}
	if uint64(len(b)) < uint64(hashOff) || hashOff/uint32(hs) < nspecial || (uint32(len(b))-hashOff)/uint32(hs) < ncode {
		return nil, errors.New("CodeDirectory hash slots outside it")
	}
	if scatter != 0 {
		return nil, errors.New("scattered CodeDirectory")
	}
	if identOff == 0 || uint64(identOff) >= uint64(len(b)) || indexByte(b, 0, identOff) < 0 {
		return nil, errors.New("CodeDirectory identifier malformed")
	}
	if teamOff != 0 && (uint64(teamOff) >= uint64(len(b)) || indexByte(b, 0, teamOff) < 0) {
		return nil, errors.New("CodeDirectory team identifier malformed")
	}
	s := &Signature{Length: length, Flags: flags, Platform: platform, HashType: hashType, HashSize: hs,
		PageShift: pageShift, HashOff: hashOff, NSpecial: nspecial, NCodeSlots: ncode, CodeLimit: uint64(limit),
		Ident: b[identOff:indexByte(b, 0, identOff)]}
	if limit64 != 0 {
		s.CodeLimit = limit64
	}
	if teamOff != 0 {
		if team := b[teamOff:indexByte(b, 0, teamOff)]; len(team) > 0 {
			s.Team = team
		}
	}
	return s, nil
}

// xmlTrue finds <key>KEY</key> followed by <true in the XML plist P (src/libval.c xml_true).
func xmlTrue(p []byte, key string) bool {
	pat := []byte("<key>" + key + "</key>")
	i := bytes.Index(p, pat)
	if i < 0 {
		return false
	}
	j := i + len(pat)
	for j < len(p) && (p[j] == ' ' || p[j] == '\t' || p[j] == '\n' || p[j] == '\r') {
		j++
	}
	return bytes.HasPrefix(p[j:], []byte("<true"))
}

// derTrue finds UTF8String KEY then BOOLEAN TRUE in the DER entitlements P (src/libval.c der_true).
func derTrue(p []byte, key string) bool {
	if len(key) > 127 {
		return false
	}
	pat := append([]byte{0x0C, byte(len(key))}, key...)
	pat = append(pat, 1, 1)
	for from := 0; ; {
		i := bytes.Index(p[from:], pat)
		if i < 0 {
			return false
		}
		i += from
		if i+len(pat) < len(p) && p[i+len(pat)] != 0 {
			return true
		}
		from = i + 1
	}
}

func anyByte(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return true
		}
	}
	return false
}

// Parse reads the embedded signature BLOB (a SuperBlob) as src/libval.c hao_codesig_parse reads it, which is how xnu
// validates one: every index entry in range, CodeDirectories valid and of distinct hash types, the one of highest
// hash rank used, at most one blob per sealed slot with the right magic, and each sealed blob matching its special
// slot (an absent one: no slot or an all-zero one).
func Parse(blob []byte) (*Signature, error) {
	if len(blob) < 12 {
		return nil, errors.New("not an embedded signature")
	}
	magic, total, count := be.Uint32(blob), be.Uint32(blob[4:]), be.Uint32(blob[8:])
	if magic != magicEmbeddedSignature || uint64(total) > uint64(len(blob)) || total < 12 {
		return nil, errors.New("not an embedded signature")
	}
	if (total-12)/8 < count {
		return nil, errors.New("signature index past its end")
	}
	type entry struct{ typ, off, magic, len uint32 }
	var index []entry
	var best *Signature
	var bestAt uint32
	bestRank, ranks, primary, seen := 0, map[int]bool{}, false, map[uint32]bool{}
	for k := range count {
		typ, off := be.Uint32(blob[12+8*k:]), be.Uint32(blob[16+8*k:])
		if off > total || total-off < 8 {
			return nil, fmt.Errorf("signature blob %d outside the signature", k)
		}
		bmagic, blen := be.Uint32(blob[off:]), be.Uint32(blob[off+4:])
		if blen > total-off || blen < 8 {
			return nil, fmt.Errorf("signature blob %d outside the signature", k)
		}
		index = append(index, entry{typ, off, bmagic, blen})
		if isCDSlot(typ) {
			cd, err := codeDirectory(blob[off : off+blen])
			if err != nil {
				return nil, err
			}
			primary = primary || typ == slotCodeDirectory
			rank := hashRank[cd.HashType]
			if ranks[rank] {
				return nil, fmt.Errorf("two CodeDirectories with hash type %d", cd.HashType)
			}
			ranks[rank] = true
			if rank > bestRank {
				bestRank, best, bestAt = rank, cd, off
			}
		} else if want, ok := sealedMagic(typ); ok {
			if bmagic != want {
				return nil, fmt.Errorf("signature blob for slot %d has magic %#x", typ, bmagic)
			}
			if seen[typ] {
				return nil, fmt.Errorf("two signature blobs for slot %d", typ)
			}
			seen[typ] = true
		}
	}
	if !primary || best == nil {
		return nil, errors.New("no CodeDirectory")
	}
	out := best
	cd := sub(blob, uint64(bestAt), uint64(bestAt)+uint64(out.Length))
	hs := uint64(out.HashSize)
	out.Sealed = map[uint32][]byte{}
	for _, s := range sealed {
		var b []byte
		for _, e := range index {
			if e.typ == s.slot && e.magic == s.magic {
				b = blob[e.off : e.off+e.len]
				break
			}
		}
		if s.slot > out.NSpecial {
			if b != nil {
				return nil, fmt.Errorf("signature blob for slot %d is not sealed by the CodeDirectory", s.slot)
			}
			continue
		}
		at := uint64(out.HashOff) - uint64(s.slot)*hs
		have := sub(cd, at, at+hs)
		if b == nil {
			if anyByte(have) {
				return nil, fmt.Errorf("signature blob for slot %d is missing", s.slot)
			}
			continue
		}
		if d, _ := Digest(out.HashType, b); !bytes.Equal(d, have) {
			return nil, fmt.Errorf("signature blob for slot %d does not match its hash", s.slot)
		}
		out.Sealed[s.slot] = b
	}
	out.CD = cd
	d, _ := Digest(out.HashType, cd)
	out.CDHash = d[:20]
	out.Ents, out.DEREnts = out.Sealed[slotEntitlements], out.Sealed[slotDEREntitlements]
	if out.Ents != nil {
		out.DLV = xmlTrue(out.Ents[8:], DLV)
	} else {
		out.DLV = out.DEREnts != nil && derTrue(out.DEREnts[8:], DLV)
	}
	return out, nil
}

// Load commands whose linkedit data the loader may read (src/libval.c unsealed_use).
var linkeditData = map[uint32]bool{0x1E: true, 0x26: true, 0x29: true, 0x2B: true, 0x2E: true, 0x80000033: true,
	0x80000034: true, 0x36: true, 0x37: true, 0x38: true, 0x3A: true}

var linkeditName = [16]byte{'_', '_', 'L', 'I', 'N', 'K', 'E', 'D', 'I', 'T'}

// UnsealedUse says what the loader would use from outside the hashed range [0, LIMIT) of the thin Mach-O MO, in the
// signature's own bytes, which its hashes do not all seal: the file range of a segment other than a read-only,
// non-executable __LINKEDIT, the file bytes of a section of any segment, or a range of linkedit data a load command
// names. Empty if nothing does.
func UnsealedUse(mo []byte, limit uint64) (string, error) {
	for c, err := range LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return "", err
		}
		type rng struct{ start, length uint64 }
		var ranges []rng
		what := "linkedit data"
		off, size := c.Off, uint64(c.Size)
		u32 := func(at int) uint64 { return uint64(le.Uint32(mo[off+at:])) }
		switch {
		case c.Cmd == LCSegment64 && size >= 72:
			vmaddr, fileoff, filesize := le.Uint64(mo[off+24:]), le.Uint64(mo[off+40:]), le.Uint64(mo[off+48:])
			initprot, nsects := le.Uint32(mo[off+60:]), u32(64)
			if !bytes.Equal(mo[off+8:off+24], linkeditName[:]) || initprot&6 != 0 {
				ranges = []rng{{fileoff, filesize}}
				what = "a segment"
				if initprot&4 != 0 {
					what = "an executable segment"
				}
			}
			if 72+nsects*80 > size {
				nsects = 0
			}
			for j := range nsects {
				at := off + 72 + int(j)*80 + 32
				addr, ssize := le.Uint64(mo[at:]), le.Uint64(mo[at+8:])
				if ssize == 0 { // zero-fill types too: the loader maps file bytes as they are
					continue
				}
				if addr < vmaddr {
					return "a section", nil
				}
				rel := addr - vmaddr
				if rel < filesize {
					// fileoff + rel + min(ssize, filesize - rel) > limit, in numbers that may pass 64 bits
					s1, c1 := bits.Add64(fileoff, rel, 0)
					s2, c2 := bits.Add64(s1, min(ssize, filesize-rel), 0)
					if c1 != 0 || c2 != 0 || s2 > limit {
						return "a section", nil
					}
				}
			}
		case linkeditData[c.Cmd] && size >= 16:
			ranges = []rng{{u32(8), u32(12)}}
		case (c.Cmd == 0x22 || c.Cmd == 0x80000022) && size >= 48:
			for i := 0; i < 10; i += 2 {
				ranges = append(ranges, rng{u32(8 + 4*i), u32(12 + 4*i)})
			}
		case c.Cmd == LCSymtab && size >= 24:
			ranges = []rng{{u32(8), u32(12) * 16}, {u32(16), u32(20)}}
		case c.Cmd == LCDysymtab && size >= 80:
			v := func(i int) uint64 { return u32(8 + 4*i) }
			// tocoff ntoc, modtaboff nmodtab, extrefsymoff (unused), indirectsymoff nindirect, extreloff nextrel, locreloff nlocrel
			ranges = []rng{{v(6), v(7) * 8}, {v(8), v(9) * 56}, {v(12), v(13) * 4}, {v(14), v(15) * 8}, {v(16), v(17) * 8}}
		}
		for _, r := range ranges {
			if r.length != 0 && (r.start > limit || r.length > limit-r.start) {
				return what, nil
			}
		}
	}
	return "", nil
}

// Verdict is what Check decides.
type Verdict struct {
	Verdict string // "valid", "invalid" or "unsigned"
	Why     string // for "invalid"
	*Signature
}

// Check decides about the signature of the thin 64-bit Mach-O MO as hao does before it runs or maps it (src/libval.c
// hao_slice_verify): "valid" when the structure holds, every page hash matches at the CodeDirectory's own page size,
// and nothing in the slice but the signature lies outside the hashed range. An error if the load commands are
// malformed or name more than one signature (hao refuses to load such a slice at all).
func Check(mo []byte) (Verdict, error) {
	off32, size32, ok, err := SignatureRange(mo)
	if err != nil {
		return Verdict{}, err
	}
	if !ok || size32 == 0 {
		return Verdict{Verdict: "unsigned"}, nil
	}
	off, size, n := uint64(off32), uint64(size32), uint64(len(mo))
	invalid := func(format string, a ...any) (Verdict, error) {
		return Verdict{Verdict: "invalid", Why: fmt.Sprintf(format, a...)}, nil
	}
	if off+size > n || size > csMaxBlob {
		return invalid("code signature [%#x, +%#x) outside the slice", off, size)
	}
	out, err := Parse(mo[off : off+size])
	if err != nil {
		return invalid("%s", err)
	}
	limit, page := out.CodeLimit, uint64(1)<<out.PageShift
	if limit < off || limit > n || n > max(limit, off+size) {
		return invalid("it covers [0, %#x) of a %#x-byte slice whose signature is at %#x", limit, n, off)
	}
	past, err := UnsealedUse(mo, limit)
	if err != nil {
		return invalid("%s", err)
	}
	if past != "" {
		return invalid("%s reaches past the hashed range [0, %#x), into the signature", past, limit)
	}
	if (limit+page-1)/page != uint64(out.NCodeSlots) {
		return invalid("the CodeDirectory hashes %d pages of a %d-byte code range", out.NCodeSlots, limit)
	}
	hs, slots := uint64(out.HashSize), uint64(out.HashOff)
	for i := range uint64(out.NCodeSlots) {
		d, _ := Digest(out.HashType, mo[i*page:min((i+1)*page, limit)])
		if !bytes.Equal(d, sub(out.CD, slots+i*hs, slots+(i+1)*hs)) {
			return invalid("page %d (offset %#x) does not match its hash", i, i*page)
		}
	}
	return Verdict{Verdict: "valid", Signature: out}, nil
}

// Info is what a slice's signature says about loading libraries.
type Info struct {
	Signed       bool
	Flags        uint32
	Platform     uint8
	Team         string // "" without one
	HasTeam      bool
	Entitlements map[string]any // the XML entitlements, as ReadPlist gives them; empty if absent or unreadable
	DLV          bool
}

// InfoOf reads what the signature of a thin 64-bit little-endian Mach-O says, from the CodeDirectory hao itself uses
// (Parse); nil if MO is not such a file. A signature hao would call malformed reads as unsigned; the page hashes are
// not checked here (Check does that).
func InfoOf(mo []byte) *Info {
	if len(mo) < 32 || le.Uint32(mo) != Magic64 {
		return nil
	}
	out := &Info{Entitlements: map[string]any{}}
	off, size, ok, err := SignatureRange(mo)
	if err != nil || !ok || size == 0 || uint64(off)+uint64(size) > uint64(len(mo)) || size > csMaxBlob {
		return out
	}
	cs, err := Parse(mo[off : uint64(off)+uint64(size)])
	if err != nil {
		return out
	}
	out.Signed, out.Flags, out.Platform, out.DLV = true, cs.Flags, cs.Platform, cs.DLV
	if cs.Team != nil {
		out.Team, out.HasTeam = string(bytes.ToValidUTF8(cs.Team, []byte("�"))), true
	}
	if cs.Ents != nil {
		if v, err := ReadPlist(cs.Ents[8:]); err == nil {
			if d, ok := v.(map[string]any); ok {
				out.Entitlements = d
			}
		}
	}
	return out
}

// LibraryValidated reports whether the program, run natively, loads only platform or same-team libraries (src/libval.c
// hao_codesig_library_validated).
func LibraryValidated(i *Info) bool {
	if i == nil || !i.Signed || i.DLV {
		return false
	}
	return i.Platform != 0 || i.Flags&(CSRuntime|CSRequireLV) != 0
}

// DyldEnvBlocked reports whether dyld ignores DYLD_* environment variables for the program natively.
func DyldEnvBlocked(i *Info) bool {
	if i == nil || !i.Signed || i.Entitlements[DyldEnv] == true {
		return false
	}
	return i.Platform != 0 || i.Flags&CSRuntime != 0
}

// Directory is where one CodeDirectory of a thin Mach-O's signature lies.
type Directory struct {
	Off      int // in the Mach-O
	HashType uint8
	HashSize int
	NSpecial uint32
	HashOff  uint32
}

// CodeDirectories lists every CodeDirectory (primary and alternates) in a thin Mach-O's signature; none without a
// signature; an error if the signature is malformed.
func CodeDirectories(mo []byte) ([]Directory, error) {
	if len(mo) < 32 || le.Uint32(mo) != Magic64 {
		return nil, errors.New("not a thin 64-bit Mach-O")
	}
	base32, size32, ok, err := SignatureRange(mo)
	if err != nil || !ok {
		return nil, err
	}
	base, size := uint64(base32), uint64(size32)
	if base+size > uint64(len(mo)) || size < 12 {
		return nil, errors.New("signature outside the file")
	}
	magic, length, count := be.Uint32(mo[base:]), uint64(be.Uint32(mo[base+4:])), uint64(be.Uint32(mo[base+8:]))
	if magic != magicEmbeddedSignature || length > size || 12+8*count > length {
		return nil, errors.New("bad signature SuperBlob")
	}
	var out []Directory
	for k := range count {
		typ, boff := be.Uint32(mo[base+12+8*k:]), uint64(be.Uint32(mo[base+16+8*k:]))
		if !isCDSlot(typ) {
			continue
		}
		if boff+44 > length {
			return nil, errors.New("CodeDirectory outside the signature")
		}
		cd := base + boff
		bmagic, blen, hashOff, nspecial := be.Uint32(mo[cd:]), uint64(be.Uint32(mo[cd+4:])), be.Uint32(mo[cd+16:]), be.Uint32(mo[cd+24:])
		hashSize, hashType := mo[cd+36], mo[cd+37]
		if bmagic != magicCodeDirectory || boff+blen > length || HashSize(hashType) == 0 || HashSize(hashType) != int(hashSize) {
			return nil, errors.New("bad CodeDirectory")
		}
		if uint64(hashSize)*uint64(nspecial) > uint64(hashOff) || uint64(hashOff) > blen {
			return nil, errors.New("special slots outside the CodeDirectory")
		}
		out = append(out, Directory{int(cd), hashType, int(hashSize), nspecial, hashOff})
	}
	return out, nil
}

// SpecialSlots gives, by hash type, the hash in special slot -SLOT of each CodeDirectory; a slot that is absent or
// all zeros (not bound) is left out.
func SpecialSlots(mo []byte, slot uint32) (map[uint8][]byte, error) {
	cds, err := CodeDirectories(mo)
	if err != nil {
		return nil, err
	}
	out := map[uint8][]byte{}
	for _, cd := range cds {
		if slot <= cd.NSpecial {
			at := uint64(cd.Off) + uint64(cd.HashOff) - uint64(slot)*uint64(cd.HashSize)
			h := sub(mo, at, at+uint64(cd.HashSize))
			if anyByte(h) {
				out[cd.HashType] = bytes.Clone(h)
			}
		}
	}
	return out, nil
}

// BindSpecialSlots gives MO (a thin Mach-O signed ad hoc) with special slot -N of every CodeDirectory set to the hash
// of data[N], or to zeros (not bound) where that is nil. Only the slot hashes change: an ad hoc signature has no CMS
// signature over the CodeDirectory, so the result is self-consistent. An error if a CodeDirectory has no room for the
// slot or the slice is not signed.
func BindSpecialSlots(mo []byte, data map[uint32][]byte) ([]byte, error) {
	out := bytes.Clone(mo)
	cds, err := CodeDirectories(mo)
	if err != nil {
		return nil, err
	}
	if len(cds) == 0 {
		return nil, errors.New("not signed")
	}
	for _, cd := range cds {
		for _, slot := range slices.Sorted(maps.Keys(data)) {
			if slot > cd.NSpecial {
				return nil, fmt.Errorf("CodeDirectory has %d special slots, slot -%d needed", cd.NSpecial, slot)
			}
			at := cd.Off + int(cd.HashOff) - int(slot)*cd.HashSize
			h := make([]byte, cd.HashSize)
			if data[slot] != nil {
				h, _ = Digest(cd.HashType, data[slot])
			}
			copy(out[at:at+cd.HashSize], h)
		}
	}
	return out, nil
}

// Constraints gives, by slot, the launch and library constraint blobs (headers included) the signature of the thin
// Mach-O MO seals; none if unsigned. An error if the signature is malformed.
func Constraints(mo []byte) (map[uint32][]byte, error) {
	off, size, ok, err := SignatureRange(mo)
	if err != nil {
		return nil, err
	}
	out := map[uint32][]byte{}
	if !ok || size == 0 {
		return out, nil
	}
	if uint64(off)+uint64(size) > uint64(len(mo)) {
		return nil, errors.New("code signature outside the slice")
	}
	s, err := Parse(mo[off : uint64(off)+uint64(size)])
	if err != nil {
		return nil, err
	}
	for k, v := range s.Sealed {
		if _, ok := ConstraintSlots[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}
