package place

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// unpack writes the tar archive R, plain or gzip, into the folder ROOT, without the first STRIP parts of each name. The
// rules are those of Python's tarfile "data" filter, which the rows' hashes were made with: permission bits without
// set-id and others' write, folders 0755, no owners, no devices. Nothing is written or linked outside ROOT.
func unpack(ctx context.Context, root *os.Root, r io.Reader, strip int) error {
	br := bufio.NewReaderSize(r, 1<<20)
	r = br
	if magic, _ := br.Peek(2); string(magic) == "\x1f\x8b" {
		z, err := gzip.NewReader(br)
		if err != nil {
			return err
		}
		defer z.Close()
		r = z
	}
	type stamp struct {
		name string
		at   time.Time
	}
	var folders []stamp
	var links []string
	buf := make([]byte, 1<<20)
	for t := tar.NewReader(r); ; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("the archive is damaged: %w", err)
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, ok := inside(h.Name, strip)
		if !ok {
			return fmt.Errorf("the archive's %q would be outside its folder", h.Name)
		}
		if name == "." {
			if h.Typeflag != tar.TypeDir && strip == 0 {
				return fmt.Errorf("the archive's %q would replace its folder", h.Name)
			}
			continue
		}
		if err := folder(root, path.Dir(name)); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := folder(root, name); err != nil {
				return err
			}
			folders = append(folders, stamp{name, h.ModTime})
		case tar.TypeReg:
			mode := fs.FileMode(h.Mode) & 0o755
			if mode&0o100 == 0 {
				mode &^= 0o111
			}
			f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			_, err = io.CopyBuffer(struct{ io.Writer }{f}, t, buf)
			if err := errors.Join(err, f.Chmod(mode|0o600), f.Close()); err != nil {
				return err
			}
			if err := root.Chtimes(name, h.ModTime, h.ModTime); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if path.IsAbs(h.Linkname) || !filepath.IsLocal(path.Join(path.Dir(name), h.Linkname)) {
				return fmt.Errorf("the archive's link %q leads outside its folder", h.Name)
			}
			if err := root.Symlink(path.Clean(h.Linkname), name); err != nil {
				return err
			}
			links = append(links, name)
		case tar.TypeLink:
			to, ok := inside(h.Linkname, strip)
			if !ok || path.IsAbs(h.Linkname) {
				return fmt.Errorf("the archive's link %q leads outside its folder", h.Name)
			}
			// A second name for a symbolic link would lead somewhere else from its own folder.
			if st, err := root.Lstat(to); err != nil || !st.Mode().IsRegular() {
				return fmt.Errorf("the archive's link %q is not to a file in it", h.Name)
			}
			if err := root.Link(to, name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the archive's %q is not a file, folder or link", h.Name)
		}
	}
	// A link in a folder that is itself a link is not where its name says: root follows it, and refuses to leave.
	for _, l := range links {
		if _, err := root.Stat(l); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the archive's link %q leads outside its folder: %w", l, err)
		}
	}
	for _, d := range slices.Backward(folders) {
		if err := root.Chtimes(d.name, d.at, d.at); err != nil {
			return err
		}
	}
	return nil
}

// inside is NAME without its first STRIP parts, "." when nothing is left, and whether it stays in the folder.
func inside(name string, strip int) (string, bool) {
	parts := slices.DeleteFunc(strings.Split(name, "/"), func(p string) bool { return p == "" || p == "." })
	name = path.Clean(strings.Join(parts[min(strip, len(parts)):], "/"))
	return name, filepath.IsLocal(name)
}

// folder makes NAME and the folders above it, 0755 whatever the umask: the row's sha256 has their modes.
func folder(root *os.Root, name string) error {
	if name == "." {
		return nil
	}
	if st, err := root.Stat(name); err == nil && st.IsDir() {
		return nil
	}
	if err := folder(root, path.Dir(name)); err != nil {
		return err
	}
	if err := root.Mkdir(name, 0o755); err != nil {
		return err
	}
	return root.Chmod(name, 0o755)
}
