package identity

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
	"howett.net/plist"
)

// typed is a property-list value with its type, so a boolean never equals an integer:
// 'b' bool, 'i' integer, 's' string, 'a' array, 'd' dictionary.
type typed struct {
	kind byte
	b    bool
	i    *big.Int
	s    string
	a    []typed
	d    map[string]typed
}

func (t typed) equal(o typed) bool {
	if t.kind != o.kind {
		return false
	}
	switch t.kind {
	case 'b':
		return t.b == o.b
	case 'i':
		return t.i.Cmp(o.i) == 0
	case 's':
		return t.s == o.s
	case 'a':
		return slices.EqualFunc(t.a, o.a, typed.equal)
	}
	return maps.EqualFunc(t.d, o.d, typed.equal)
}

// pyString writes S as Python's json.dumps does: ASCII only, the rest as \\uXXXX.
func pyString(b *strings.Builder, s string) {
	var out bytes.Buffer
	pyjson.String(&out, s)
	b.Write(out.Bytes())
}

// json writes T as json.dumps(value, sort_keys=True) writes the Python's typed value: a pair of its kind and its value.
func (t typed) json(b *strings.Builder) {
	b.WriteString(`["` + string(t.kind) + `", `)
	switch t.kind {
	case 'b':
		if t.b {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case 'i':
		b.WriteString(t.i.String())
	case 's':
		pyString(b, t.s)
	case 'a':
		b.WriteByte('[')
		for k, v := range t.a {
			if k > 0 {
				b.WriteString(", ")
			}
			v.json(b)
		}
		b.WriteByte(']')
	case 'd':
		b.WriteByte('{')
		for k, key := range slices.Sorted(maps.Keys(t.d)) {
			if k > 0 {
				b.WriteString(", ")
			}
			pyString(b, key)
			b.WriteString(": ")
			t.d[key].json(b)
		}
		b.WriteByte('}')
	}
	b.WriteByte(']')
}

// der reads one DER item of data[at:end], strictly: minimal lengths, items inside their container, BOOLEAN 00/FF,
// minimal INTEGER, dictionaries with unique UTF8String keys.
func der(data []byte, at, end, depth int) (typed, int, error) {
	if depth > maxDepth || at+2 > end {
		return typed{}, 0, errors.New("DER too deep or truncated")
	}
	tag, length := data[at], int(data[at+1])
	at += 2
	if length&0x80 != 0 {
		n := length & 0x7f
		if n < 1 || n > 3 || at+n > end || data[at] == 0 {
			return typed{}, 0, errors.New("bad DER length")
		}
		length = 0
		for _, c := range data[at : at+n] {
			length = length<<8 | int(c)
		}
		at += n
		if length < 0x80 || length < 1<<(8*(n-1)) {
			return typed{}, 0, errors.New("DER length not minimal")
		}
	}
	stop := at + length
	if stop > end {
		return typed{}, 0, errors.New("DER item runs past its container")
	}
	body := data[at:stop]
	switch tag {
	case 0x0c:
		if !utf8.Valid(body) {
			return typed{}, 0, errors.New("a DER string is not text")
		}
		return typed{kind: 's', s: string(body)}, stop, nil
	case 0x01:
		if len(body) != 1 || body[0] != 0 && body[0] != 0xff {
			return typed{}, 0, errors.New("bad DER BOOLEAN")
		}
		return typed{kind: 'b', b: body[0] == 0xff}, stop, nil
	case 0x02:
		if len(body) == 0 || len(body) > 1 && (body[0] == 0 && body[1] < 0x80 || body[0] == 0xff && body[1] >= 0x80) {
			return typed{}, 0, errors.New("bad DER INTEGER")
		}
		v := new(big.Int).SetBytes(body)
		if body[0]&0x80 != 0 {
			v.Sub(v, new(big.Int).Lsh(big.NewInt(1), uint(8*len(body))))
		}
		return typed{kind: 'i', i: v}, stop, nil
	case 0x30, 0xb0:
		items := []typed{}
		for p := at; p < stop; {
			item, next, err := der(data, p, stop, depth+1)
			if err != nil {
				return typed{}, 0, err
			}
			items, p = append(items, item), next
		}
		if tag == 0x30 {
			return typed{kind: 'a', a: items}, stop, nil
		}
		out := map[string]typed{}
		for _, item := range items {
			if item.kind != 'a' || len(item.a) != 2 || item.a[0].kind != 's' {
				return typed{}, 0, errors.New("bad DER dictionary entry")
			}
			if _, twice := out[item.a[0].s]; twice {
				return typed{}, 0, errors.New("bad DER dictionary entry")
			}
			out[item.a[0].s] = item.a[1]
		}
		return typed{kind: 'd', d: out}, stop, nil
	}
	return typed{}, 0, fmt.Errorf("unsupported DER tag %#x", tag)
}

// typedOf gives a parsed property-list value its types.
func typedOf(value any, depth int) (typed, error) {
	if depth > maxDepth {
		return typed{}, errors.New("entitlements too deep")
	}
	switch v := value.(type) {
	case bool:
		return typed{kind: 'b', b: v}, nil
	case uint64:
		return typed{kind: 'i', i: new(big.Int).SetUint64(v)}, nil
	case int64:
		return typed{kind: 'i', i: big.NewInt(v)}, nil
	case string:
		return typed{kind: 's', s: v}, nil
	case []any:
		out := typed{kind: 'a', a: []typed{}}
		for _, x := range v {
			t, err := typedOf(x, depth+1)
			if err != nil {
				return typed{}, err
			}
			out.a = append(out.a, t)
		}
		return out, nil
	case map[string]any:
		out := typed{kind: 'd', d: map[string]typed{}}
		for k, x := range v {
			t, err := typedOf(x, depth+1)
			if err != nil {
				return typed{}, err
			}
			out.d[k] = t
		}
		return out, nil
	}
	return typed{}, fmt.Errorf("unsupported entitlement value %T", value)
}

// xmlEntitlements reads the payload of an XML entitlements blob: an XML or binary property list, no other form.
func xmlEntitlements(payload []byte) (typed, error) {
	text := bytes.TrimPrefix(payload, []byte{0xef, 0xbb, 0xbf})
	if !bytes.HasPrefix(text, []byte("<?xml")) && !bytes.HasPrefix(text, []byte("<plist")) && !bytes.HasPrefix(payload, []byte("bplist00")) {
		return typed{}, errors.New("the XML entitlements are not a property list")
	}
	var value any
	format, err := plist.Unmarshal(payload, &value)
	if err != nil || format != plist.XMLFormat && format != plist.BinaryFormat {
		return typed{}, errors.New("the XML entitlements are not a property list")
	}
	return typedOf(value, 0)
}

// profile is what the one accepted signature layout says.
type profile struct {
	cdhash, identifier   string
	policy, entitlements string
	slackAt              uint64 // where the bytes after the SuperBlob begin
	slack                []byte // up to the end of the signature space
}

var adhocSlots = []uint32{0, 2, 5, 7, 0x10000} // what codesign writes for an ad hoc signature with entitlements

// signatureProfile reads the one signature layout this accepts, strictly: exactly one LC_CODE_SIGNATURE and one
// __LINKEDIT, the signature at the end of the slice, __LINKEDIT ending with it; the SuperBlob's blobs contiguous right
// after its index, in the slots codesign writes for an ad hoc signature with entitlements and no other: one SHA-256
// CodeDirectory (so nothing chooses between directories), requirements, empty CMS, XML and DER entitlements that agree
// by type. The policy is a sha256 of the CodeDirectory's every field but its code hashes and of the requirements blob.
// pageShift is the code page size codesign uses for the slice (12; 14 for an arm64 slice); bound names further special
// slots that may hash a file (3: a bundle's resource seal).
func signatureProfile(data []byte, pageShift byte, bound ...uint32) (*profile, error) {
	cmds, err := commands(data)
	if err != nil {
		return nil, err
	}
	var sig, link []uint64
	all := 0
	for _, c := range cmds {
		if c.cmd == 0x1d {
			all++
			if c.length == 16 {
				sig = append(sig, c.at)
			}
		}
		if c.cmd == 0x19 && c.length >= 72 && trimmed(data[c.at+8:c.at+24]) == "__LINKEDIT" {
			link = append(link, c.at)
		}
	}
	if len(sig) != 1 || len(link) != 1 || all != 1 {
		return nil, errors.New("not exactly one code signature and one __LINKEDIT")
	}
	size := uint64(len(data))
	dataoff, datasize := uint64(le.Uint32(data[sig[0]+8:])), uint64(le.Uint32(data[sig[0]+12:]))
	vmsize, fileoff, filesize := le.Uint64(data[link[0]+32:]), le.Uint64(data[link[0]+40:]), le.Uint64(data[link[0]+48:])
	if datasize > maxSignature || dataoff+datasize != size || fileoff > size || filesize != size-fileoff || fileoff > dataoff ||
		vmsize != (filesize+0xfff)&^0xfff && vmsize != (filesize+0x3fff)&^0x3fff {
		return nil, errors.New("signature or __LINKEDIT not where codesign puts them")
	}
	blob := data[dataoff:]
	if len(blob) < 12 {
		return nil, errors.New("not an ad hoc SuperBlob")
	}
	total, count := uint64(be.Uint32(blob[4:])), uint64(be.Uint32(blob[8:]))
	if !bytes.Equal(blob[:4], sbMagic) || total > datasize || count != uint64(len(adhocSlots)) {
		return nil, errors.New("not an ad hoc SuperBlob")
	}
	blobs := map[uint32][]byte{}
	at := 12 + 8*count
	if at > uint64(len(blob)) {
		return nil, errors.New("not an ad hoc SuperBlob")
	}
	for k := range count {
		kind, off := be.Uint32(blob[12+8*k:]), uint64(be.Uint32(blob[12+8*k+4:]))
		if _, twice := blobs[kind]; off != at || off+8 > total || twice {
			return nil, errors.New("SuperBlob blobs not contiguous after the index")
		}
		n := uint64(be.Uint32(blob[off+4:]))
		if n < 8 || off+n > total {
			return nil, errors.New("bad SuperBlob blob")
		}
		blobs[kind], at = blob[off:off+n], off+n
	}
	have := slices.Sorted(maps.Keys(blobs))
	if at != total || !slices.Equal(have, adhocSlots) {
		return nil, fmt.Errorf("SuperBlob slots %s, not %s", pyList(have), pyList(adhocSlots))
	}
	if !bytes.Equal(blobs[0x10000], emptyCMS) || !bytes.HasPrefix(blobs[2], []byte{0xfa, 0xde, 0x0c, 0x01}) {
		return nil, errors.New("CMS not the empty ad hoc one, or no requirements blob")
	}
	cd := blobs[0]
	if !bytes.HasPrefix(cd, []byte{0xfa, 0xde, 0x0c, 0x02}) || len(cd) < 88 {
		return nil, errors.New("bad CodeDirectory")
	}
	n := uint64(len(cd))
	version, flags, hashOffset, identOffset := be.Uint32(cd[8:]), be.Uint32(cd[12:]), uint64(be.Uint32(cd[16:])), uint64(be.Uint32(cd[20:]))
	nSpecial, nCode, limit := uint64(be.Uint32(cd[24:])), uint64(be.Uint32(cd[28:])), uint64(be.Uint32(cd[32:]))
	hashSize, hashType, page := cd[36], cd[37], cd[39]
	if version != 0x20400 && version != 0x20500 && version != 0x20600 || flags&csAdhoc == 0 || hashType != 2 || hashSize != 32 ||
		page != pageShift || limit != dataoff || nCode != (limit+(1<<page)-1)>>page || nSpecial < 7 ||
		32*nCode > n || hashOffset != n-32*nCode || hashOffset < 32*nSpecial || identOffset < 88 || identOffset >= hashOffset {
		return nil, errors.New("CodeDirectory is not a plain SHA-256 ad hoc one covering the whole slice")
	}
	identEnd := bytes.IndexByte(cd[identOffset:hashOffset], 0)
	if identEnd < 0 {
		return nil, errors.New("the CodeDirectory's identifier does not end")
	}
	ident := cd[identOffset:][:identEnd]
	special := func(i uint64) []byte { return cd[hashOffset-32*i:][:32] }
	for _, slot := range []uint32{2, 5, 7} { // requirements, XML and DER entitlements: bound here
		if h := sha256.Sum256(blobs[slot]); !bytes.Equal(special(uint64(slot)), h[:]) {
			return nil, fmt.Errorf("special slot -%d does not hash its blob", slot)
		}
	}
	for slot := uint64(3); slot <= nSpecial; slot++ { // resources, app-specific, DMG and beyond: absent
		if slot != 5 && slot != 7 && !slices.Contains(bound, uint32(slot)) && !bytes.Equal(special(slot), make([]byte, 32)) {
			return nil, fmt.Errorf("special slot -%d is not empty", slot)
		}
	}
	fixed := cd[8:hashOffset] // every field, the identifier and every special slot (-1 Info.plist)
	xml, derBlob := blobs[5], blobs[7]
	if !bytes.HasPrefix(xml, []byte{0xfa, 0xde, 0x71, 0x71}) || !bytes.HasPrefix(derBlob, []byte{0xfa, 0xde, 0x71, 0x72}) {
		return nil, errors.New("bad entitlements blobs")
	}
	fromXML, err := xmlEntitlements(xml[8:])
	if err != nil {
		return nil, err
	}
	if len(derBlob) < 10 || derBlob[8] != 0x70 { // [APPLICATION 16] { INTEGER 1, [16] dictionary }
		return nil, errors.New("bad DER entitlements")
	}
	body := append([]byte{0x30}, derBlob[9:]...)
	inner, end, err := der(body, 0, len(body), 0)
	if err != nil {
		return nil, err
	}
	if end != len(body) || inner.kind != 'a' || len(inner.a) != 2 || inner.a[0].kind != 'i' || inner.a[0].i.Cmp(big.NewInt(1)) != 0 || inner.a[1].kind != 'd' {
		return nil, errors.New("bad DER entitlements")
	}
	if !inner.a[1].equal(fromXML) {
		return nil, errors.New("DER and XML entitlements differ")
	}
	if !utf8.Valid(ident) {
		return nil, errors.New("the CodeDirectory's identifier is not text")
	}
	var text strings.Builder
	fromXML.json(&text)
	h := sha256.Sum256(cd)
	return &profile{cdhash: fmt.Sprintf("%x", h[:20]), identifier: string(ident),
		policy:  sha256hex(slices.Concat(fixed, []byte("\x00requirements\x00"), blobs[2])),
		slackAt: dataoff + total, slack: blob[total:], entitlements: sha256hex([]byte(text.String()))}, nil
}

// slackProblem says why the signature's slack is not exactly the one this layout allows, or "". codesign leaves the
// input's old signature where its new one is shorter than the space it reserves, and the input's old signature is the
// original's. So the slack must be the original's slice bytes at the same offsets, byte for byte, and zeros past the
// original's end: one value for a given layout, nothing to choose. moved is how far the edit moved the signature's
// start (an edit that grows __LINKEDIT moves the original's old signature with it).
func slackProblem(p *profile, reference []byte, moved int64) string {
	from := int64(p.slackAt) - moved
	for i, got := range p.slack {
		var want byte
		if at := from + int64(i); at < 0 {
			want = ^got // before the original begins: nothing there to equal
		} else if at < int64(len(reference)) {
			want = reference[at]
		}
		if got != want {
			return fmt.Sprintf("signature slack at offset %#x is not the original's byte there (or zero past its end)", p.slackAt+uint64(i))
		}
	}
	return ""
}

// pyList writes numbers as Python shows a list of them.
func pyList(v []uint32) string {
	var parts []string
	for _, x := range v {
		parts = append(parts, fmt.Sprint(x))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
