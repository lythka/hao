package write

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The macOS images are 23.7 GB and several recipes of the kit read them. They are written once, to the first recipe's
// folder of the kit on the drive; every other place is a hard link. Three things stand in for the copies the Python
// makes of them to have checked bytes nobody else can change:
//   - Image writes them itself, from a reader, hashes them while writing and gives a file its name only when it has the
//     sha256 the release pins;
//   - the volume belongs to this user and is written only through folders opened before;
//   - Verify reads them back at the end and compares them with the row again, so a change in between is found before
//     the drive gets its manifest. What is made from them on the way has a pinned sha256 of its own.

// buildDir is where a producer that does not know the kit's layout yet (make-on-mac --userspace-on) puts them instead.
const buildDir = ".hao-build"

// Row is a folder row of pipeline/inputs: its name, the sha256 lock.py gives its content, and what that leaves out.
type Row struct {
	Name    string
	SHA256  string
	Without []string
}

// ReadRow reads a row's file (pipeline/inputs/golden/26B131/golden_gate_userspace).
func ReadRow(file string) (Row, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return Row{}, err
	}
	r := Row{Name: filepath.Base(file)}
	for line := range strings.Lines(string(b)) {
		words := strings.Fields(line)
		switch {
		case len(words) > 3 && words[0] == "#" && words[1] == "hash:" && words[2] == "without":
			for _, w := range words[3:] {
				if w == "#" {
					break
				}
				r.Without = append(r.Without, w)
			}
		case len(words) > 1 && words[0] == "#" && words[1] == "hash:":
			return Row{}, fmt.Errorf("%s: a row with %q is not written in place", file, strings.TrimSpace(line))
		case len(words) == 2 && !strings.HasPrefix(words[0], "#"):
			r.SHA256 = words[0]
		}
	}
	if len(r.SHA256) != sha256.Size*2 {
		return Row{}, fmt.Errorf("%s has no sha256", file)
	}
	return r, nil
}

// Places are the folders of the kit that hold row ROW, the first one first. PLAN is what `patches.py plan` prints for the
// assembly's set, before anything is made; the kit's patches.txt says the same once it is staged. The numbers are
// inputs.sh's: the recipe's place in the plan.
func Places(plan []byte, row string) ([]string, error) {
	var out []string
	n := 0
	for s := bufio.NewScanner(bytes.NewReader(plan)); s.Scan(); {
		words := strings.Fields(s.Text())
		if len(words) < 2 || words[0] == "recovery" {
			continue
		}
		n++
		folder := "post"
		if words[0] == "oclp-hook" {
			folder = "hooks"
		}
		if slices.Contains(words[2:], row) {
			out = append(out, fmt.Sprintf("%s/%02d-%s/inputs/%s", folder, n, words[1], row))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no recipe of the plan reads %s", row)
	}
	return out, nil
}

// Images is the folder of the kit on the drive the macOS images are written to.
type Images struct {
	drive *Drive
	dir   string
	// Dir is that folder's path, resolved: KIT_IN_PLACE for golden-run --stage-kit.
	Dir string
}

// Images makes the folder for row ROW at its first place in PLAN.
func (d *Drive) Images(ctx context.Context, plan []byte, row string) (*Images, error) {
	const what = "the macOS images have no place on the drive"
	if err := d.Check(ctx); err != nil {
		return nil, err
	}
	places, err := Places(plan, row)
	if err != nil {
		return nil, d.stop(ctx, what, err)
	}
	im := &Images{drive: d, dir: path.Join("kit", places[0])}
	if err := d.kit().folder(im.dir); err != nil {
		return nil, d.stop(ctx, what, err)
	}
	top, err := resolved(d.kit().Mount)
	if err != nil {
		return nil, d.stop(ctx, what, err)
	}
	im.Dir = filepath.Join(top, im.dir)
	return im, nil
}

// Write writes the image NAME (filesystem.dmg) from R, counting its bytes. It has that name only once it is whole, has
// SIZE bytes and the sha256 WANT, and is on the drive. WANT may be empty for the small files beside the images: the row's
// own sha256 covers identity.plist, and nothing pins userspace.json, as before.
func (im *Images) Write(ctx context.Context, rep *work.Report, name string, r io.Reader, size int64, want string) error {
	const what = "a macOS image could not be written to the drive"
	v := im.drive.kit()
	if name != path.Base(name) || name == "." || name == ".." {
		return im.drive.stop(ctx, what, fmt.Errorf("%q is not a file name", name))
	}
	rep.Item(name)
	part, out := path.Join(im.dir, "."+name+".part"), path.Join(im.dir, name)
	if _, err := v.root.Lstat(out); err == nil {
		return im.drive.stop(ctx, what, fmt.Errorf("%s: %w", out, fs.ErrExist))
	}
	got, err := v.put(ctx, rep, part, io.LimitReader(r, size+1), meta{mode: 0o644})
	if err != nil {
		return im.drive.stop(ctx, what, err)
	}
	v.paths = slices.DeleteFunc(v.paths, func(p string) bool { return p == part })
	v.small = slices.DeleteFunc(v.small, func(p string) bool { return p == part })
	info, err := v.root.Lstat(part)
	if err == nil && (info.Size() != size || (want != "" && got != want)) {
		err = fmt.Errorf("%s has %d bytes and sha256 %s, not %d and %s", name, info.Size(), got, size, want)
	}
	if err == nil {
		err = v.root.Rename(part, out)
	}
	if err != nil {
		return im.drive.stop(ctx, what, errors.Join(err, v.root.Remove(part)))
	}
	v.paths = append(v.paths, out)
	if size < smallFile {
		v.small = append(v.small, out)
	}
	return nil
}

// Flush returns when the images are on the drive itself.
func (im *Images) Flush(ctx context.Context) error {
	return im.drive.stop(ctx, "the macOS images could not be written to the drive", im.drive.kit().flush(ctx))
}

// LinkFrom makes ROWPATH, the row's path in the store, a link to the images, which is how the parts made from them and the
// kit's staging find them. Only links of an earlier run are replaced: this one, or the folder above it, which make-on-mac
// links to the drive it wrote to.
func (im *Images) LinkFrom(rowPath string) error {
	for _, p := range []string{filepath.Dir(rowPath), rowPath} {
		if info, err := os.Lstat(p); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(rowPath), 0o755); err != nil {
		return err
	}
	return os.Symlink(im.Dir, rowPath)
}

// placedRow is a row whose files were made on the drive, and every folder of HAO that has them.
type placedRow struct {
	row    Row
	places []string
}

// adopt puts what a link of the staged kit points to in its place, when that is on this drive: where it is already, moved
// there the first time, and hard links after that. Links to anywhere else are left to the caller.
func (d *Drive) adopt(s *source, rows []Row) func(entry) (bool, error) {
	v := d.kit()
	first := map[string]string{} // where it was → where it is
	return func(e entry) (bool, error) {
		top, err := resolved(v.Mount)
		if err != nil {
			return false, err
		}
		target, err := resolved(filepath.Join(s.root.Name(), e.name))
		if errors.Is(err, fs.ErrNotExist) && filepath.IsAbs(e.link) {
			target, err = filepath.Clean(e.link), nil // gone: first has it when it was moved
		} else if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		from, err := filepath.Rel(top, target)
		if err != nil || !(strings.HasPrefix(from, buildDir+"/") || strings.HasPrefix(from, "kit/")) {
			return false, nil
		}
		i := slices.IndexFunc(rows, func(r Row) bool { return r.Name == path.Base(e.name) })
		if i < 0 {
			return false, fmt.Errorf("%s is on the drive already, and no row says what it must hold", e.name)
		}
		out := path.Join("kit", e.name)
		switch at, moved := first[from]; {
		case moved:
			if err := v.linkTree(at, out); err != nil {
				return false, err
			}
		case from == out:
			first[from] = out
		default:
			if _, err := v.root.Lstat(from); err != nil {
				return false, fmt.Errorf("%s points to %s, which is not on the drive", e.name, target)
			}
			if err := v.folder(path.Dir(out)); err != nil {
				return false, err
			}
			if err := v.root.Rename(from, out); err != nil {
				return false, err
			}
			first[from] = out
			for i, p := range v.paths {
				if rest, ok := strings.CutPrefix(p, from+"/"); ok {
					v.paths[i] = path.Join(out, rest)
				}
			}
			for i, p := range v.small {
				if rest, ok := strings.CutPrefix(p, from+"/"); ok {
					v.small[i] = path.Join(out, rest)
				}
			}
			for dir := path.Dir(from); dir != "." && dir != "kit"; dir = path.Dir(dir) {
				if v.root.Remove(dir) != nil { // not empty: something else is there
					break
				}
			}
		}
		j := slices.IndexFunc(d.rows, func(p placedRow) bool { return p.row.Name == rows[i].Name })
		if j < 0 {
			d.rows = append(d.rows, placedRow{row: rows[i]})
			j = len(d.rows) - 1
		}
		d.rows[j].places = append(d.rows[j].places, out)
		return true, nil
	}
}

// linkTree makes OUT the same folder as FIRST, every file a hard link.
func (v *volume) linkTree(first, out string) error {
	if err := v.folder(out); err != nil {
		return err
	}
	all, err := list(context.Background(), v.root, first, nil)
	if err != nil {
		return err
	}
	for _, e := range all {
		to := path.Join(out, strings.TrimPrefix(e.name, first+"/"))
		switch {
		case e.info.IsDir():
			err = v.folder(to)
		case e.isLink():
			err = v.symlink(e.link, to, e.info.Mode())
		default:
			err = v.link(e.name, to)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// contentSHA256 is lock.py's content_sha256 of the folder TOP: a line for each entry with its name, mode and sha256, link
// target or "dir". HASH gives a file's sha256.
func contentSHA256(ctx context.Context, root *os.Root, top string, without []string, hash func(string) (string, error)) (string, error) {
	left := func(rel string) bool {
		return slices.ContainsFunc(without, func(w string) bool {
			return rel == w || strings.HasPrefix(rel, strings.TrimRight(w, "/")+"/")
		})
	}
	all, err := list(ctx, root, top, nil)
	if err != nil {
		return "", err
	}
	// lock.py's order: all of a folder's entries by name, then what is in its folders
	in := map[string][]entry{}
	for _, e := range all {
		in[path.Dir(e.name)] = append(in[path.Dir(e.name)], e)
	}
	h := sha256.New()
	var walk func(string) error
	walk = func(dir string) error {
		entries := in[dir]
		slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(path.Base(a.name), path.Base(b.name)) })
		for _, e := range entries {
			rel := e.name
			if top != "." {
				rel = strings.TrimPrefix(e.name, top+"/")
			}
			if left(rel) {
				continue
			}
			body := "dir"
			switch {
			case e.isLink():
				body = "link " + e.link
			case e.info.Mode().IsRegular():
				got, err := hash(e.name)
				if err != nil {
					return err
				}
				body = "file " + got
			case !e.info.IsDir():
				return fmt.Errorf("%s is not a file, folder or link", e.name)
			}
			fmt.Fprintf(h, "%s %s %s\n", rel, perm(e.info), body)
		}
		for _, e := range entries {
			if e.info.IsDir() {
				if err := walk(e.name); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(path.Clean(top)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
