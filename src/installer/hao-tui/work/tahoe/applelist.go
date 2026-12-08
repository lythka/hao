package tahoe

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// restricted marks a file only Apple's own programs may change (SF_RESTRICTED).
const restricted = 0x80000

// meta is what Apple records of a file. The unpacked copy has neither its owner nor its flags.
type meta struct {
	uid, gid    uint64
	mode, flags uint64
	xattrs      map[string]string // name to value in hex
	master      string            // the file it is another name of, whose record this is
}

// hostXattrs are attributes a Mac adds to files by itself: never Apple's.
var hostXattrs = []string{"com.apple.provenance", "com.apple.quarantine", "com.apple.macl"}

// fileMode is the mode hao's folders keep a file with. Its installed mode is in the manifest: a person may not set every
// mode of Apple's, so a restricted file is 0644 here whatever it will be.
func (m meta) fileMode() uint32 {
	if m.flags&restricted != 0 {
		return 0o644
	}
	return uint32(m.mode) | 0o600
}

// readList reads Apple's list of the installed System, an Apple Archive without contents: what it says about NEED. aa can
// list it too, but not the values of extended attributes.
func readList(r io.Reader, need paths, links []link) (map[string]meta, error) {
	out := map[string]meta{}
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		head := make([]byte, 6)
		if _, err := io.ReadFull(br, head); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if m := string(head[:4]); m != "YAA1" && m != "AA01" {
			return nil, fmt.Errorf("an entry begins with %q", m)
		}
		size := int(binary.LittleEndian.Uint16(head[4:]))
		if size < 6 {
			return nil, errors.New("an entry is too short")
		}
		body := make([]byte, size-6)
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, err
		}
		e, err := parseEntry(body, br)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(e.path, "\t\n") {
			return nil, fmt.Errorf("a name with a tab or a line end: %q", e.path)
		}
		if !need.has(e.path) || !e.owned && e.alias {
			continue // an alias has no record of its own
		}
		if !e.owned {
			return nil, fmt.Errorf("%s has no owner", e.path)
		}
		if e.xattrs, err = readXattrs(e.blob); err != nil {
			return nil, fmt.Errorf("%s: %w", e.path, err)
		}
		out[e.path] = e.meta
	}
	for _, l := range links {
		if m, ok := out[l.master]; ok && need.has(l.alias) {
			m.master = l.master
			out[l.alias] = m
		}
	}
	return out, nil
}

// entry is one entry of an Apple Archive, as far as it is used.
type entry struct {
	meta
	path         string
	owned, alias bool
	blob         []byte // the extended attributes
}

// fixed are the sizes of the fields that are neither a number, a text nor contents.
var fixed = map[byte]int{'F': 4, 'G': 20, 'H': 32, 'I': 48, 'J': 64, 'T': 12, 'S': 8}

// parseEntry reads the fields in BODY: a name of three letters, a type and the value. Contents follow the entry in R.
func parseEntry(body []byte, r io.Reader) (e entry, err error) {
	type content struct {
		name string
		size uint64
	}
	var contents []content
	for len(body) > 0 {
		if len(body) < 4 {
			return e, io.ErrUnexpectedEOF
		}
		name, kind := string(body[:3]), body[3]
		body = body[4:]
		take := func(n int) []byte {
			if n > len(body) {
				err = io.ErrUnexpectedEOF
				return make([]byte, n)
			}
			b := body[:n]
			body = body[n:]
			return b
		}
		number := func(n int) uint64 {
			var b [8]byte
			copy(b[:], take(n))
			return binary.LittleEndian.Uint64(b[:])
		}
		switch kind {
		case '1', '2', '4', '8':
			v := number(int(kind - '0'))
			switch name {
			case "UID":
				e.uid, e.owned = v, true
			case "GID":
				e.gid = v
			case "MOD":
				e.mode = v & 0o7777
			case "FLG":
				e.flags = v
			case "HLC":
				e.alias = true
			}
		case 'P':
			if b := take(int(number(2))); name == "PAT" {
				e.path = string(b)
			}
		case 'A', 'B', 'C':
			contents = append(contents, content{name, number(2 << (kind - 'A'))})
		case '*':
		default:
			n, ok := fixed[kind]
			if !ok {
				return e, fmt.Errorf("a field %s%c is not one hao knows", name, kind)
			}
			take(n)
		}
		if err != nil {
			return e, err
		}
	}
	if e.path == "" {
		e.path = "."
	}
	for _, c := range contents {
		if c.name != "XAT" {
			_, err = io.CopyN(io.Discard, r, int64(c.size))
		} else if c.size > 64<<20 {
			err = errors.New("its extended attributes are too large")
		} else {
			e.blob = make([]byte, c.size)
			_, err = io.ReadFull(r, e.blob)
		}
		if err != nil {
			return e, err
		}
	}
	return e, nil
}

// readXattrs reads records of a length, a name, a zero byte and a value.
func readXattrs(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for len(b) > 0 {
		if len(b) < 4 {
			return nil, io.ErrUnexpectedEOF
		}
		n := binary.LittleEndian.Uint32(b)
		if n < 4 || uint64(n) > uint64(len(b)) {
			return nil, io.ErrUnexpectedEOF
		}
		name, value, _ := bytes.Cut(b[4:n], []byte{0})
		out[string(name)] = hex.EncodeToString(value)
		b = b[n:]
	}
	maps.DeleteFunc(out, func(name, _ string) bool { return slices.Contains(hostXattrs, name) })
	return out, nil
}
