// Package kdk expands Apple's Kernel Debug Kit: from its disk image to a folder with the kit's kernel extensions and its
// SystemVersion.plist, which is all the installer uses of it. The files are the ones `pkgutil --expand-full` gives.
//
// pkgutil is not in a Recovery, so it is not used. The image is attached with hdiutil; the package's list is read here
// (xar.go); the payload, cpio in Apple's pbzx compression, is unpacked by /usr/bin/aa, which reads both and is in the
// Recovery. The Go standard library and go.mod have nothing that reads pbzx (xz inside), and cpio(1), bsdtar(1) and
// ditto(1) do not know it either.
package kdk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// What the installer uses of the kit, as paths in the made folder.
const (
	Extensions    = "System/Library/Extensions"
	SystemVersion = "System/Library/CoreServices/SystemVersion.plist"
)

// Where the image has them.
const (
	packageName = "KernelDebugKit.pkg"
	payloadName = "KDK.pkg/Payload"
)

// Config is what the kit is expanded from and to.
type Config struct {
	Image string      // the kit's disk image (input row kdk), a whole local file
	Pin   apple27.Pin // what it must be
	Work  string      // a folder of this user's for the checked copy of the image and its mount point
	Out   string      // the folder to make, in a folder of this user's; it must not be there

	aa      string                                                                          // a test gives its own program
	mounted func(context.Context, *work.Report, string, string, func(*os.Root) error) error // and its own image
	clone   func(src, dst string) error                                                     // and a volume that cannot share
}

// Expand makes c.Out from the kit's image: Extensions whole and SystemVersion.plist, with the modes and links the package
// gives them. The image is copied and checked first, so that no one else's use of it is in the way or is ended. Nothing
// is left in c.Work, and c.Out is there only when it is whole. It has two counted phases.
func Expand(ctx context.Context, rep *work.Report, c Config) (err error) {
	if c.aa == "" {
		c.aa = "/usr/bin/aa"
	}
	if c.mounted == nil {
		c.mounted = func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error) error {
			return apple27.Mounted(ctx, rep, dir, image, fn)
		}
	}
	if c.clone == nil {
		c.clone = func(src, dst string) error { return unix.Clonefile(src, dst, unix.CLONE_NOOWNERCOPY) }
	}
	if len(c.Pin.SHA256) != 2*sha256.Size {
		return fault("the Kernel Debug Kit has no checksum to be checked against", nil)
	}
	if _, e := os.Lstat(c.Out); e == nil {
		return fault("the folder for the Kernel Debug Kit's files is there already", errors.New(c.Out))
	}
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx) // the person's own stop, not the failure it caused
		}
	}()
	dir, err := os.MkdirTemp(c.Work, "kdk-") // 0700
	if err != nil {
		return apple27.Failed(notRead, err)
	}
	defer func() { err = errors.Join(err, removeAll(dir)) }()
	// Beside the folder to make: its last step is then a rename.
	part, err := os.MkdirTemp(filepath.Dir(c.Out), ".kdk-")
	if err != nil {
		return apple27.Failed(notExpanded, err)
	}
	defer func() { err = errors.Join(err, removeAll(part)) }()

	image := filepath.Join(dir, "kdk.dmg")
	if err := take(ctx, rep, c, image); err != nil {
		return err
	}
	tree, opened := filepath.Join(part, "kdk"), false
	var inside error
	err = c.mounted(ctx, rep, dir, image, func(root *os.Root) error {
		opened = true
		inside = unpack(ctx, rep, c.aa, root, tree)
		return inside
	})
	switch {
	case err != nil && !opened && ctx.Err() == nil:
		return apple27.Failed("the Kernel Debug Kit's image could not be opened", errors.Unwrap(err))
	case inside != nil:
		return inside // in a person's words; the image is detached all the same
	case err != nil:
		return err
	}
	if err := layout(tree, true); err != nil {
		return err
	}
	if err := os.Rename(tree, c.Out); err != nil {
		return apple27.Failed(notExpanded, err)
	}
	rep.Log(work.Info, "the Kernel Debug Kit's kernel extensions are unpacked")
	return nil
}

const (
	notRead     = "the Kernel Debug Kit could not be read"
	notExpanded = "the Kernel Debug Kit could not be expanded"
)

// take makes DST a copy of the image and checks it against its pin: a clone where the volume can share it.
func take(ctx context.Context, rep *work.Report, c Config, dst string) error {
	src, pin := c.Image, c.Pin
	st, err := os.Stat(src)
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a file", src)
	}
	if err != nil {
		return apple27.Failed(notRead, err)
	}
	rep.Phase("checking", st.Size())
	h := sha256.New()
	if c.clone(src, dst) == nil {
		var f *os.File
		if f, err = os.Open(dst); err == nil {
			err = copyCounted(ctx, h, f, rep.Add)
			f.Close()
		}
	} else {
		var in, out *os.File
		if in, err = os.Open(src); err == nil {
			if out, err = os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
				err = errors.Join(copyCounted(ctx, io.MultiWriter(out, h), in, rep.Add), out.Close())
			}
			in.Close()
		}
	}
	if err != nil {
		return apple27.Failed(notRead, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != pin.SHA256 {
		return &work.Stop{What: "the Kernel Debug Kit is not the file this release expects", Why: "the checksum is different",
			Left: "nothing was made from it", Do: []string{"Start again: hao downloads it again when it is not the right one."},
			Err: fmt.Errorf("%s: sha256 %s, want %s", src, got, pin.SHA256)}
	}
	return nil
}

// unpack takes what is used out of the package in the mounted ROOT into the new folder TREE.
func unpack(ctx context.Context, rep *work.Report, aa string, root *os.Root, tree string) error {
	f, err := root.Open(packageName)
	if err != nil {
		return lacks(err.Error())
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return apple27.Failed(notRead, err)
	}
	payload, err := member(f, st.Size(), payloadName)
	if err != nil {
		return lacks(err.Error())
	}
	rep.Phase("unpacking", payload.Size())
	if err := os.Mkdir(tree, 0o700); err != nil {
		return apple27.Failed(notExpanded, err)
	}
	// Whole paths, not prefixes: a folder named Extensions2 is not taken. Owners and flags can only be set by root, and
	// pkgutil does not set them either.
	cmd := apple27.Command(ctx, aa, "extract", "-d", tree, "-exclude-field", "uid,gid,flg",
		"-include-regex", `^(\./)?`+Extensions+`(/.*)?$`,
		"-include-regex", `^(\./)?`+strings.ReplaceAll(SystemVersion, ".", `\.`)+`$`)
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	in, err := cmd.StdinPipe()
	if err != nil {
		return apple27.Failed(notExpanded, err)
	}
	if err := cmd.Start(); err != nil {
		return apple27.Failed(notExpanded, err)
	}
	fed := copyCounted(ctx, in, payload, rep.Add)
	in.Close()
	if err := cmd.Wait(); err != nil {
		return apple27.Failed(notExpanded, fmt.Errorf("aa: %w: %s", errors.Join(err, fed), bytes.TrimSpace(said.Bytes())))
	}
	if fed != nil {
		return apple27.Failed(notExpanded, fed)
	}
	return nil
}

// settle checks that TREE holds what is used and nothing else, and opens the folders above it to readers, as the package
// has them.
func layout(tree string, setMode bool) error {
	for dir, want := range map[string][]string{
		"": {"System"}, "System": {"Library"}, "System/Library": {"CoreServices", "Extensions"},
		filepath.Dir(SystemVersion): {filepath.Base(SystemVersion)},
	} {
		entries, err := os.ReadDir(filepath.Join(tree, dir))
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if err != nil || !slices.Equal(got, want) {
			return lacks(fmt.Sprintf("%s holds %q, not %q", filepath.Join("/", dir), got, want))
		}
		if setMode {
			if err := os.Chmod(filepath.Join(tree, dir), 0o755); err != nil {
				return apple27.Failed(notExpanded, err)
			}
		}
	}
	kexts, err := os.ReadDir(filepath.Join(tree, Extensions))
	if st, e := os.Lstat(filepath.Join(tree, SystemVersion)); err != nil || len(kexts) == 0 || e != nil || !st.Mode().IsRegular() {
		return lacks("it holds no kernel extensions or no SystemVersion.plist")
	}
	return nil
}

// lacks is an image that is not a Kernel Debug Kit as hao knows it.
func lacks(why string) error {
	return &work.Stop{What: "the Kernel Debug Kit lacks something hao needs", Why: why, Left: "nothing was made from it",
		Do: []string{"Send a report: this release of hao and this Kernel Debug Kit do not go together."}}
}

// fault is a wrong call: nothing was read or written.
func fault(what string, err error) error {
	return &work.Stop{What: what, Left: "nothing was made", Do: []string{"Send a report: it is a fault in hao."}, Err: err}
}

func copyCounted(ctx context.Context, w io.Writer, r io.Reader, count func(int64)) error {
	buf := make([]byte, 1<<20)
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

// removeAll removes the private folder DIR. A folder of the kit may be closed to writing.
func removeAll(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(name, 0o700) // before its entries are read
		}
		return nil
	})
	return os.RemoveAll(dir)
}
