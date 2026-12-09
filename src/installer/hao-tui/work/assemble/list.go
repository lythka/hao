package assemble

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// A volume as a list: every path with its type, mode, owner, flags, attributes, link target and sha256. Two images made
// from the same kit by two assemblers are compared volume by volume with it. It only reads.

// Entry is one path of a volume.
type Entry struct {
	Path   string            `json:"path"`
	Type   string            `json:"type"` // file, dir, link, other
	Mode   string            `json:"mode"` // four octal digits, with the set-ID and sticky bits
	UID    uint32            `json:"uid"`
	GID    uint32            `json:"gid"`
	Flags  string            `json:"flags"` // st_flags, hexadecimal
	Xattrs map[string]string `json:"xattrs,omitempty"`
	Link   string            `json:"link,omitempty"`
	Size   int64             `json:"size"`
	SHA256 string            `json:"sha256,omitempty"`
	Links  uint16            `json:"links"` // hard links, of a file
	Mtime  string            `json:"mtime"` // seconds.nanoseconds
	Birth  string            `json:"birth"`
	Error  string            `json:"error,omitempty"` // what could not be read
}

// ListVolume lists everything below DIR that is on DIR's own volume, in the order of the paths, one JSON object per line
// to W. COUNT gets the bytes that were hashed. What cannot be read is listed with its error and does not end the list.
func ListVolume(ctx context.Context, dir string, w io.Writer, count func(int64)) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	top, err := vol.At(root, "")
	if err != nil {
		return err
	}
	here, err := top.Lstat()
	top.Close()
	if err != nil {
		return err
	}
	out := bufio.NewWriter(w)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, walkErr error) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		e := Entry{Path: name}
		if walkErr != nil {
			e.Error = walkErr.Error()
			return enc.Encode(e)
		}
		other := listEntry(root, name, &e, count)
		if err := enc.Encode(e); err != nil {
			return err
		}
		if d.IsDir() && name != "." && other != here.Dev { // another volume is mounted here: not this one's content
			return fs.SkipDir
		}
		return nil
	})
	return errorsJoin(err, out.Flush())
}

func errorsJoin(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// listEntry fills E for NAME and returns the device it is on.
func listEntry(root *os.Root, name string, e *Entry, count func(int64)) int32 {
	n, err := vol.At(root, strings.TrimPrefix(name, "."))
	if err != nil {
		e.Error = err.Error()
		return 0
	}
	defer n.Close()
	st, err := n.Lstat()
	if err != nil {
		e.Error = err.Error()
		return 0
	}
	e.Mode, e.UID, e.GID = fmt.Sprintf("%04o", st.Mode&0o7777), st.Uid, st.Gid
	e.Flags = fmt.Sprintf("%x", st.Flags)
	e.Mtime = fmt.Sprintf("%d.%09d", st.Mtim.Sec, st.Mtim.Nsec)
	e.Birth = fmt.Sprintf("%d.%09d", st.Btim.Sec, st.Btim.Nsec)
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		e.Type = "dir"
	case unix.S_IFLNK:
		e.Type = "link"
		if e.Link, err = root.Readlink(name); err != nil {
			e.Error = err.Error()
		}
	case unix.S_IFREG:
		e.Type, e.Size, e.Links = "file", st.Size, st.Nlink
		if e.SHA256, err = hashFile(root, name, count); err != nil {
			e.Error = err.Error()
		}
	default:
		e.Type = "other"
	}
	if e.Type != "other" { // a device or pipe is not opened
		attrs, err := n.Xattrs()
		if err != nil && e.Error == "" {
			e.Error = "attributes: " + err.Error()
		}
		for k, v := range attrs {
			if e.Xattrs == nil {
				e.Xattrs = map[string]string{}
			}
			if len(v) <= 64 {
				e.Xattrs[k] = hex.EncodeToString(v)
			} else {
				e.Xattrs[k] = "sha256:" + sha256Hex(v)
			}
		}
	}
	return st.Dev
}

func hashFile(root *os.Root, name string, count func(int64)) (string, error) {
	f, err := vol.OpenPlain(root, name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if count != nil && n > 0 {
			count(int64(n))
		}
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

// ReadList reads what ListVolume wrote.
func ReadList(r io.Reader) ([]Entry, error) {
	var out []Entry
	d := json.NewDecoder(r)
	for {
		var e Entry
		if err := d.Decode(&e); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
}

// Compare is how two lists are compared.
type Compare struct {
	// Times compares modification and creation times too. Two builds differ in most of them.
	Times bool
	// Skip leaves out paths that are one of these or below one: what macOS itself writes to a mounted volume
	// (.fseventsd, .Spotlight-V100).
	Skip []string
	// SkipXattrs leaves out attributes by name: what this Mac adds to files it copies (com.apple.provenance).
	SkipXattrs []string
}

// Difference is one path that is not the same in two lists.
type Difference struct {
	Path string
	What string // "only in A", "only in B", or the fields that differ with both values
}

func (d Difference) String() string { return d.Path + ": " + d.What }

// Differences are the paths of A and B that are not the same, in the order of the paths.
func (c Compare) Differences(a, b []Entry) []Difference {
	index := func(list []Entry) map[string]Entry {
		m := map[string]Entry{}
		for _, e := range list {
			if !slices.ContainsFunc(c.Skip, func(s string) bool { return e.Path == s || strings.HasPrefix(e.Path, s+"/") }) {
				m[e.Path] = e
			}
		}
		return m
	}
	ma, mb := index(a), index(b)
	names := slices.Collect(mapKeys(ma))
	for n := range mb {
		if _, ok := ma[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var out []Difference
	for _, n := range names {
		x, inA := ma[n]
		y, inB := mb[n]
		switch {
		case !inB:
			out = append(out, Difference{n, "only in A (" + x.Type + ")"})
		case !inA:
			out = append(out, Difference{n, "only in B (" + y.Type + ")"})
		default:
			if what := c.fields(x, y); len(what) > 0 {
				out = append(out, Difference{n, strings.Join(what, "; ")})
			}
		}
	}
	return out
}

func (c Compare) fields(x, y Entry) []string {
	var what []string
	differ := func(name string, a, b any) {
		if a != b {
			what = append(what, fmt.Sprintf("%s %v | %v", name, a, b))
		}
	}
	differ("type", x.Type, y.Type)
	differ("mode", x.Mode, y.Mode)
	differ("owner", fmt.Sprintf("%d:%d", x.UID, x.GID), fmt.Sprintf("%d:%d", y.UID, y.GID))
	differ("flags", x.Flags, y.Flags)
	differ("link", x.Link, y.Link)
	differ("size", x.Size, y.Size)
	differ("sha256", x.SHA256, y.SHA256)
	differ("hard links", x.Links, y.Links)
	differ("error", x.Error, y.Error)
	names := slices.Collect(mapKeys(x.Xattrs))
	for n := range y.Xattrs {
		if _, ok := x.Xattrs[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	for _, n := range names {
		if !slices.Contains(c.SkipXattrs, n) {
			xv, xok := x.Xattrs[n]
			yv, yok := y.Xattrs[n]
			if !xok {
				xv = "(none)"
			}
			if !yok {
				yv = "(none)"
			}
			differ("attribute "+n, xv, yv)
		}
	}
	if c.Times {
		differ("mtime", x.Mtime, y.Mtime)
		differ("birth", x.Birth, y.Birth)
	}
	return what
}
