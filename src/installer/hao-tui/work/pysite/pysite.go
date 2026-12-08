// Package pysite makes the row python_site: the site-packages folder hao's Python tools import, unpacked from the pinned
// PyPI wheels (the rows python_site_*). A wheel is a zip, read with the standard library; hao's part is to say which
// wheels, which of their files, and with which modes.
//
// Each wheel is unpacked as it is: its files byte for byte, 0755 when the archive marks them executable and 0644
// otherwise (pip's modes under umask 022), its own dist-info with RECORD. Left out, as nothing imports them: what a
// wheel keeps in NAME.data other than purelib and platlib (scripts, data, headers). The result depends only on the
// wheels, so the row's sha256 holds on any Mac.
package pysite

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// Row is the row the step makes, work.MakeStep(Row) among the steps.
const Row = "python_site"

const (
	prefix = "python_site_"           // the rows that are its wheels
	common = "pipeline/inputs/common" // the folder that has them
	block  = 1 << 20
)

// Config is what the row is made from.
type Config struct {
	Top    string      // the hao tree: its common rows name the wheels
	Tree   *place.Tree // its rows: where the result goes and what it must be
	Work   string      // a folder of this user's on the row's volume; about 30 MB are used for a short time
	Commit string      // hao's commit, for the row's record

	before func(rel string) // a test acts just before a file is written
}

// wheel is one pinned wheel, open.
type wheel struct {
	row  place.Row
	file *os.File
	size int64
}

// member is one file of the site.
type member struct {
	rel  string
	from *zip.File
	mode fs.FileMode
}

// Make makes the row, or keeps it when an earlier run did. It takes its place only when it is what hao's files say.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer func() {
		var s *work.Stop
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case !errors.As(err, &s):
			err = apple27.Failed("the Python packages hao's tools use could not be made", err)
		}
	}()
	row, ok := c.Tree.Find(Row)
	if !ok || row.SHA256 == "-" {
		return fmt.Errorf("hao's files have no checksum for %s", Row)
	}
	if ok, err := kept(ctx, rep, row); ok || err != nil {
		return err
	}
	rows, err := wheelRows(c)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(c.Work, "pysite-") // only this user can open it
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	// Undo again at the job's end: after a fault in hao, or when something still held a file now.
	rep.Run().Undo("remove "+dir, func(context.Context) error { return os.RemoveAll(dir) })
	defer func() { _ = os.RemoveAll(dir) }()

	rep.Phases(3)
	wheels, err := open(ctx, rep, rows)
	defer func() {
		for _, w := range wheels {
			_ = w.file.Close()
		}
	}()
	if err != nil {
		return err
	}
	files, err := members(wheels)
	if err != nil {
		return err
	}
	site := filepath.Join(dir, "site")
	written, err := unpack(ctx, rep, c, files, site)
	if err != nil {
		return err
	}
	rep.Phase("checking", written)
	rep.Item(Row)
	staged := row
	staged.Path = site
	if err := staged.Check(ctx, rep.Add); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return &work.Stop{What: "the Python packages did not come out as this release expects", Why: "a checksum is different",
			Left: "they were removed", Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
	}
	if err := put(c, row, rows, len(files), dir, site); err != nil {
		return err
	}
	rep.Item("")
	rep.Note(fmt.Sprintf("%d files from %d packages, checked", len(files), len(rows)))
	return nil
}

// kept reports a row of an earlier run that is there and right. One that is there and not right is refused: it is not
// overwritten.
func kept(ctx context.Context, rep *work.Report, row place.Row) (bool, error) {
	if _, err := os.Lstat(row.Path); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	rep.Phase("checking", 0) // how much there is to read is not known before it is read
	rep.Item(Row)
	err := row.Check(ctx, rep.Add)
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	if err != nil {
		return false, &work.Stop{What: "the Python packages that are there are not the ones this release names", Why: "a checksum is different",
			Left: "they were not overwritten", Do: []string{"Move " + row.Path + " away and start again: hao makes it again."}, Err: err}
	}
	rep.Keep()
	return true, nil
}

// fault is something about the wheels that no start again changes.
func fault(why string, err error) error {
	return &work.Stop{What: "the Python packages cannot be put together", Why: why, Left: "nothing was put in place",
		Do: []string{"Send a report: it is a fault in this release of hao."}, Err: err}
}

// wheelRows are the wheels' rows, in the order of their names: the order they are unpacked in.
func wheelRows(c Config) ([]place.Row, error) {
	lock := filepath.Join(c.Top, common)
	all, err := c.Tree.Rows(lock)
	if err != nil {
		return nil, err
	}
	var out []place.Row
	for _, name := range slices.Sorted(maps.Keys(all)) {
		r := all[name]
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if !strings.HasSuffix(filepath.Base(r.Path), ".whl") {
			return nil, fault("a package is not a wheel", fmt.Errorf("%s: %s is not a wheel", name, r.Path))
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, fault("this release names no packages", fmt.Errorf("no %s* rows in %s", prefix, lock))
	}
	return out, nil
}

// open opens every wheel and refuses one that is not its row's file. What is unpacked is read from the file that was
// checked, not from its name again.
func open(ctx context.Context, rep *work.Report, rows []place.Row) (wheels []wheel, err error) {
	bad := func(r place.Row, why string, err error) error {
		return &work.Stop{What: "a downloaded Python package cannot be used", Why: why, Left: "nothing was made from it",
			Do: []string{"Move " + r.Path + " away and start again: hao puts the right file there."}, Err: err}
	}
	var total int64
	for _, r := range rows {
		f, err := os.OpenFile(r.Path, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			return wheels, bad(r, "it could not be opened", err)
		}
		w := wheel{row: r, file: f}
		wheels = append(wheels, w)
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			return wheels, bad(r, "it is not a file", errors.Join(err, fmt.Errorf("%s: %s is not a file", r.Name, r.Path)))
		}
		wheels[len(wheels)-1].size = st.Size()
		total += st.Size()
	}
	rep.Phase("opening", total)
	for _, w := range wheels {
		rep.Item(filepath.Base(w.row.Path))
		h := sha256.New()
		if err := copyCounted(ctx, h, io.NewSectionReader(w.file, 0, w.size), rep.Add); err != nil {
			return wheels, bad(w.row, "it could not be read", err)
		}
		if sum := hex.EncodeToString(h.Sum(nil)); sum != w.row.SHA256 {
			return wheels, bad(w.row, "it is not the file this release names", fmt.Errorf("%s: %s is not %s", w.row.Name, w.row.Path, w.row.SHA256))
		}
	}
	return wheels, nil
}

// members are the files of the site and the wheel entry each comes from. A name that could leave the site is refused, and
// so is a file two entries write.
func members(wheels []wheel) ([]member, error) {
	var out []member
	written := map[string]string{}
	for _, w := range wheels {
		name := filepath.Base(w.row.Path)
		z, err := zip.NewReader(w.file, w.size)
		if err != nil {
			return nil, fault("a package cannot be read as a wheel", fmt.Errorf("%s: %w", name, err))
		}
		for _, f := range z.File {
			if strings.HasSuffix(f.Name, "/") {
				continue // a folder: made when a file needs it
			}
			// Whole and plain names only: nothing absolute, no "..", and no "." or empty part a second spelling of a name
			// could hide behind.
			if strings.ContainsRune(f.Name, 0) || path.Clean(f.Name) != f.Name || !filepath.IsLocal(f.Name) {
				return nil, fault("a package holds a file that would leave its folder", fmt.Errorf("%s: unsafe entry %q", name, f.Name))
			}
			if f.Flags&1 != 0 {
				return nil, fault("a package holds an encrypted file", fmt.Errorf("%s: %q is encrypted", name, f.Name))
			}
			rel := f.Name
			if parts := strings.Split(f.Name, "/"); strings.HasSuffix(parts[0], ".data") {
				if len(parts) <= 2 || parts[1] != "purelib" && parts[1] != "platlib" {
					continue // scripts, data, headers: not imported
				}
				rel = strings.Join(parts[2:], "/")
			}
			if other, ok := written[rel]; ok {
				return nil, fault("two packages hold the same file", fmt.Errorf("%s and %s both write %s", other, w.row.Name, rel))
			}
			written[rel] = w.row.Name
			// as pip installs it (umask 022): executable when the archive marks it so
			mode := fs.FileMode(0o644)
			if (f.ExternalAttrs>>16)&0o111 != 0 {
				mode = 0o755
			}
			out = append(out, member{rel, f, mode})
		}
	}
	return out, nil
}

// unpack writes FILES into the new folder SITE and says how many bytes. Every name is opened below SITE itself, so
// nothing is written anywhere else; the modes are set, so this user's umask does not reach the result.
func unpack(ctx context.Context, rep *work.Report, c Config, files []member, site string) (written int64, err error) {
	var total uint64
	for _, m := range files {
		total += m.from.UncompressedSize64
	}
	rep.Phase("unpacking", int64(total))
	if err := os.Mkdir(site, 0o755); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(site)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	made := map[string]bool{".": true}
	folder := func(dir string) error {
		var missing []string
		for ; !made[dir]; dir = path.Dir(dir) {
			missing = append(missing, dir)
		}
		for _, d := range slices.Backward(missing) {
			if err := root.Mkdir(d, 0o755); err != nil {
				return err
			}
			if err := root.Chmod(d, 0o755); err != nil {
				return err
			}
			made[d] = true
		}
		return nil
	}
	count := func(n int64) { written += n; rep.Add(n) }
	for _, m := range files {
		if c.before != nil {
			c.before(m.rel)
		}
		if ctx.Err() != nil {
			return written, context.Cause(ctx)
		}
		rep.Item(m.rel)
		if err := folder(path.Dir(m.rel)); err != nil {
			return written, err
		}
		if err := write(ctx, root, m, count); err != nil {
			return written, fmt.Errorf("%s: %w", m.rel, err)
		}
	}
	return written, os.Chmod(site, 0o755)
}

// write makes one file of the site. The zip reader refuses bytes that are not the entry's own (its size and CRC).
func write(ctx context.Context, root *os.Root, m member, count func(int64)) error {
	in, err := m.from.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(m.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(copyCounted(ctx, out, in, count), out.Chmod(m.mode), out.Close())
}

// copyCounted copies R to its end, counting, and stops soon after CTX ends.
func copyCounted(ctx context.Context, w io.Writer, r io.Reader, count func(int64)) error {
	buf := make([]byte, block)
	for {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		n, err := r.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
			count(int64(n))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// put gives the checked SITE its place in one step, after the record of who made it: the record is beside the row and
// outside its checksum, and the row being there says the record is.
func put(c Config, row place.Row, rows []place.Row, files int, dir, site string) error {
	type from struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	}
	wheels := map[string]from{}
	for _, r := range rows {
		wheels[r.Name] = from{filepath.Base(r.Path), r.SHA256}
	}
	b, err := json.MarshalIndent(map[string]any{"unit": "src/installer/hao-tui/work/pysite", "operation": "make", "commit": c.Commit,
		"wheels": wheels, "files": files, "content_sha256": row.SHA256}, "", "  ")
	if err != nil {
		return err
	}
	parent := filepath.Dir(row.Path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	record := filepath.Join(dir, "build.json")
	if err := os.WriteFile(record, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := errors.Join(os.Chmod(record, 0o644), os.Rename(record, filepath.Join(parent, "build.json"))); err != nil {
		return err
	}
	if err := unix.RenamexNp(site, row.Path, unix.RENAME_EXCL); err != nil { // never over something that came since
		return &fs.PathError{Op: "move", Path: row.Path, Err: err}
	}
	return nil
}
