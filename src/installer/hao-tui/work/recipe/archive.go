package recipe

import (
	"archive/tar"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

// member is one entry of an archive: a file ('f'), a folder ('d') or a symbolic link ('l').
type member struct {
	name   string // without "./" and without a "/" at its end
	raw    string // as the archive names it, without a "/" at its end
	kind   byte
	typ    byte // a tar's type flag
	mode   int64
	uid    int
	gid    int
	mtime  int64
	link   string
	flags  []string
	xattrs map[string][]byte

	file *os.File // an uncompressed archive: the bytes are read when they are wanted
	off  int64
	size int64
	data []byte
}

func (m *member) read() ([]byte, error) {
	if m.file == nil {
		return m.data, nil
	}
	b := make([]byte, m.size)
	_, err := m.file.ReadAt(b, m.off)
	if err == io.EOF {
		err = nil
	}
	return b, err
}

// chflags names a tar's SCHILY.fflags may carry: those an install sets, and "compressed", how a file is stored.
var archiveFlags = []string{"restricted", "schg", "uchg", "sunlnk", "hidden", "nodump", "compressed"}

// counter counts what a tar reader has taken: after a header, that is where the member's bytes are.
type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}

// tarFile is an open tar with its entries in order.
type tarFile struct {
	file    *os.File
	members []*member
}

func (t *tarFile) Close() error { return t.file.Close() }

// openTar reads the entries of the tar at PATH, plain or compressed. STRICT refuses what an install cannot make (a device,
// an unknown flag), as unpacking does; without it such an entry is listed and never read.
func openTar(file string, strict bool) (*tarFile, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	out := &tarFile{file: f}
	var magic [6]byte
	n, _ := f.ReadAt(magic[:], 0)
	var r io.Reader = f
	plain := true
	switch {
	case n >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		if r, err = gzip.NewReader(f); err != nil {
			f.Close()
			return nil, err
		}
		plain = false
	case n >= 3 && string(magic[:3]) == "BZh":
		r, plain = bzip2.NewReader(f), false
	case n >= 6 && string(magic[:6]) == "\xfd7zXZ\x00":
		f.Close()
		return nil, fmt.Errorf("an xz archive is not read")
	}
	count := &counter{r: r}
	tr := tar.NewReader(count)
	global := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			for k, v := range h.PAXRecords {
				global[k] = v
			}
			continue
		}
		raw := strings.TrimRight(h.Name, "/")
		if raw == "" && strings.HasPrefix(h.Name, "/") {
			raw = "/"
		}
		m := &member{raw: raw, name: strings.TrimPrefix(raw, "./"), typ: h.Typeflag, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid,
			mtime: h.ModTime.Unix(), xattrs: map[string][]byte{}}
		records := map[string]string{}
		for k, v := range global {
			records[k] = v
		}
		for k, v := range h.PAXRecords {
			records[k] = v
		}
		for k, v := range records {
			if name, ok := strings.CutPrefix(k, "LIBARCHIVE.xattr."); ok { // bsdtar's form: URL-quoted name, base64 value
				if u, err := url.PathUnescape(name); err == nil {
					name = u
				}
				b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(v, "="))
				if err != nil {
					f.Close()
					return nil, fmt.Errorf("%s: attribute %s: %w", m.name, name, err)
				}
				m.xattrs[name] = b
			} else if k == "SCHILY.fflags" {
				for _, x := range strings.Split(v, ",") {
					if x != "" {
						m.flags = append(m.flags, x)
					}
				}
			}
		}
		for k, v := range records { // the GNU form, where bsdtar's is absent
			if name, ok := strings.CutPrefix(k, "SCHILY.xattr."); ok {
				if _, there := m.xattrs[name]; !there {
					m.xattrs[name] = []byte(v)
				}
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			m.kind = 'd'
		case tar.TypeSymlink:
			m.kind, m.link = 'l', h.Linkname
		case tar.TypeReg, tar.TypeRegA, tar.TypeCont, tar.TypeGNUSparse:
			m.kind = 'f'
		case tar.TypeLink:
			m.kind, m.link = 'f', h.Linkname
		}
		if strict {
			var unknown []string
			for _, x := range m.flags {
				if !slices.Contains(archiveFlags, x) && !slices.Contains(unknown, x) {
					unknown = append(unknown, x)
				}
			}
			if unknown != nil {
				slices.Sort(unknown)
				f.Close()
				return nil, fmt.Errorf("%s: flags %s", m.name, strings.Join(unknown, ", "))
			}
			if m.kind == 0 {
				f.Close()
				return nil, fmt.Errorf("%s: a b'%c' entry (only files, folders and links are installed)", m.name, h.Typeflag)
			}
		}
		if m.kind == 'f' && h.Typeflag != tar.TypeLink {
			if plain && h.Typeflag != tar.TypeGNUSparse && len(h.PAXRecords["GNU.sparse.map"]) == 0 && h.PAXRecords["GNU.sparse.major"] == "" {
				m.file, m.off, m.size = f, count.n, h.Size
			} else if m.data, err = io.ReadAll(tr); err != nil {
				f.Close()
				return nil, err
			}
		}
		out.members = append(out.members, m)
	}
	return out, nil
}

// content is the bytes of the file member M, a hard link's from the member it names (the newest one before it).
func (t *tarFile) content(m *member) ([]byte, error) {
	for depth := 0; m != nil && depth < 40; depth++ {
		if m.typ != tar.TypeLink && m.typ != tar.TypeSymlink {
			if m.kind != 'f' {
				return nil, nil
			}
			return m.read()
		}
		at := slices.Index(t.members, m)
		want, before := m.link, t.members[:at]
		if m.typ == tar.TypeSymlink { // as tarfile follows it: from the link's own folder, anywhere in the archive
			want, before = path.Clean(path.Join(path.Dir(m.raw), m.link)), t.members
		}
		m = nil
		for i := len(before) - 1; i >= 0; i-- {
			if before[i].raw == want {
				m = before[i]
				break
			}
		}
	}
	return nil, nil
}

// byName is the archive's entries by name; a name that comes twice is its last entry.
func (t *tarFile) byName() map[string]*member {
	out := map[string]*member{}
	for _, m := range t.members {
		out[m.name] = m
	}
	return out
}

// archiveMembers are the entries of the archive at PATH by name: a ditto cpio ("070707") or a tar. Only files, folders and
// links; a tar's hard link reads as a file. The names "" and "." are left out.
func archiveMembers(file string) (map[string]*member, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	var magic [6]byte
	_, _ = f.ReadAt(magic[:], 0)
	f.Close()
	if string(magic[:]) == "070707" {
		return cpioMembers(file)
	}
	t, err := openTar(file, true)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	out := map[string]*member{}
	for _, m := range t.members {
		if m.name == "" || m.name == "." {
			continue
		}
		c := *m
		if m.kind == 'f' {
			if c.data, err = t.content(m); err != nil {
				return nil, err
			}
		}
		c.file = nil
		if m.typ == tar.TypeLink {
			c.link = ""
		}
		out[m.name] = &c
	}
	return out, nil
}

// appleDouble is the extended attributes an AppleDouble file ("._NAME") carries, as `ditto -x` restores them onto NAME: the
// Finder info (when not all zeros), a resource fork (when not empty) and every attribute of the Finder info entry's block.
func appleDouble(blob []byte) (out map[string][]byte, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, fmt.Errorf("a damaged AppleDouble file")
		}
	}()
	be := binary.BigEndian
	if be.Uint32(blob) != 0x00051607 {
		return nil, fmt.Errorf("not an AppleDouble file")
	}
	out = map[string][]byte{}
	for i := range int(be.Uint16(blob[24:])) {
		e := blob[26+12*i:]
		id, off, length := be.Uint32(e), int(be.Uint32(e[4:])), int(be.Uint32(e[8:]))
		if id == 2 && length > 0 {
			out["com.apple.ResourceFork"] = cut(blob, off, off+length)
		}
		if id != 9 {
			continue
		}
		if info := cut(blob, off, off+32); !bytes.Equal(info, make([]byte, len(info))) {
			out["com.apple.FinderInfo"] = info
		}
		lo, hi := min(off+32, len(blob)), min(off+length, len(blob))
		at := -1
		if lo < hi {
			at = bytes.Index(blob[lo:hi], []byte("ATTR"))
		}
		if at < 0 {
			continue
		}
		at += lo
		q := at + 36
		for range int(be.Uint16(blob[at+34:])) {
			q = (q + 3) &^ 3
			voff, vlen, nlen := int(be.Uint32(blob[q:])), int(be.Uint32(blob[q+4:])), int(blob[q+10])
			out[string(cut(blob, q+11, q+10+nlen))] = cut(blob, voff, voff+vlen)
			q += 11 + nlen
		}
	}
	return out, nil
}

// cut is b[lo:hi] where it exists, as a Python slice.
func cut(b []byte, lo, hi int) []byte {
	lo, hi = min(max(lo, 0), len(b)), min(max(hi, 0), len(b))
	if lo >= hi {
		return []byte{}
	}
	return b[lo:hi]
}

// cpioMembers are the entries of a ditto cpio (odc headers): each "._NAME" AppleDouble entry beside a member NAME becomes
// NAME's extended attributes and is not itself a member, as `ditto -x` restores it.
func cpioMembers(file string) (map[string]*member, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	type entry struct {
		mode, uid, gid, mtime int64
		start, size           int
	}
	raw := map[string]entry{}
	var order []string
	octal := func(b []byte) (int64, error) { return strconv.ParseInt(string(b), 8, 64) }
	for at := 0; ; {
		if at+76 > len(data) || string(data[at:at+6]) != "070707" {
			return nil, fmt.Errorf("cpio header expected at %d", at)
		}
		h := data[at : at+76]
		var v [6]int64
		for i, f := range [][2]int{{18, 24}, {24, 30}, {30, 36}, {48, 59}, {59, 65}, {65, 76}} {
			if v[i], err = octal(h[f[0]:f[1]]); err != nil {
				return nil, fmt.Errorf("cpio header at %d: %w", at, err)
			}
		}
		namesize, size := int(v[4]), int(v[5])
		if namesize < 1 || at+76+namesize+size > len(data) {
			return nil, fmt.Errorf("cpio entry at %d is cut off", at)
		}
		name := string(data[at+76 : at+75+namesize])
		e := entry{v[0], v[1], v[2], v[3], at + 76 + namesize, size}
		at += 76 + namesize + size
		if name == "TRAILER!!!" {
			break
		}
		name = strings.TrimPrefix(name, "./")
		if name != "" && name != "." {
			if _, there := raw[name]; !there {
				order = append(order, name)
			}
			raw[name] = e
		}
	}
	double := func(e entry) bool {
		return e.size >= 4 && bytes.Equal(data[e.start:e.start+4], []byte{0, 5, 0x16, 7})
	}
	out := map[string]*member{}
	for _, name := range order {
		e := raw[name]
		prefix, base := "", name
		if i := strings.LastIndex(name, "/"); i >= 0 {
			prefix, base = name[:i+1], name[i+1:]
		}
		if _, beside := raw[prefix+strings.TrimPrefix(base, "._")]; strings.HasPrefix(base, "._") && beside && double(e) {
			continue // NAME's AppleDouble: its attributes, below
		}
		m := &member{name: name, raw: name, mode: e.mode & 0o7777, uid: int(e.uid), gid: int(e.gid), mtime: e.mtime, xattrs: map[string][]byte{}}
		switch e.mode & 0o170000 {
		case 0o040000:
			m.kind = 'd'
		case 0o120000:
			m.kind = 'l'
		case 0o100000:
			m.kind = 'f'
		default:
			return nil, fmt.Errorf("%s: a cpio entry of mode %o (only files, folders and links are installed)", name, e.mode)
		}
		if d, ok := raw[prefix+"._"+base]; ok && double(d) {
			if m.xattrs, err = appleDouble(data[d.start : d.start+d.size : d.start+d.size]); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		body := data[e.start : e.start+e.size]
		if m.kind == 'l' {
			m.link = string(body)
		} else if m.kind == 'f' {
			m.data = body
		}
		out[name] = m
	}
	return out, nil
}
