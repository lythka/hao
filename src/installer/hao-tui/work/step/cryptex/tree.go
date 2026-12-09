package cryptex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// CopyTree replaces the ordinary contents of a freshly mounted cryptex, leaving APFS's own folders in place.
func CopyTree(ctx context.Context, source, target string) error {
	src, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	dst, err := filepath.EvalSymlinks(target)
	if err != nil {
		return err
	}
	src, err = filepath.Abs(src)
	if err != nil {
		return err
	}
	dst, err = filepath.Abs(dst)
	if err != nil {
		return err
	}
	if src == dst || src == "/" || dst == "/" || strings.HasPrefix(src, dst+"/") || strings.HasPrefix(dst, src+"/") {
		return errors.New("overlapping cryptex views")
	}
	// The source may be Apple's mounted cryptex. The replacement must be the mount point of an image.
	images, err := plistCommand(ctx, apple, "/usr/bin/hdiutil", "info", "-plist")
	if err != nil {
		return err
	}
	for _, i := range images.List("images") {
		row := engine.AsDict(i)
		if row.Str("image-path") == "" {
			continue
		}
		for _, entity := range row.List("system-entities") {
			mount := engine.AsDict(entity).Str("mount-point")
			resolved, err := filepath.EvalSymlinks(mount)
			if err == nil && resolved == dst {
				return copyTree(ctx, src, dst, apple)
			}
		}
	}
	return fmt.Errorf("%s is not an attached image mount point", dst)
}
func copyTree(ctx context.Context, src, dst string, run command) error {
	source, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer target.Close()
	keep := func(n string) bool { return n == ".fseventsd" || n == ".Spotlight-V100" || n == ".Trashes" }
	old, err := fs.ReadDir(target.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range old {
		n := entry.Name()
		if keep(n) {
			continue
		}
		flag := "-RP"
		if entry.Type()&os.ModeSymlink != 0 {
			flag = "-h"
		}
		if _, err = run(ctx, "/usr/bin/chflags", flag, "noschg,nouchg,norestricted", filepath.Join(dst, n)); err != nil {
			return err
		}
		if err = target.RemoveAll(n); err != nil {
			return err
		}
	}
	entries, err := fs.ReadDir(source.FS(), ".")
	if err != nil {
		return err
	}
	c := copier{src, dst, source, target, run}
	for _, entry := range entries {
		if n := entry.Name(); !keep(n) {
			if err := c.path(ctx, n, entry.Type()&os.ModeSymlink != 0); err != nil {
				return err
			}
		}
	}
	return nil
}

// copier copies entries of one mounted tree into another, by their path below the top.
type copier struct {
	src, dst       string
	source, target *os.Root
	run            command
}

// path copies REL, which is not in the target yet, with everything below it: owners, flags, attributes and access
// lists as they are, and the set-ID modes a copy can drop put back. A link is copied as a link.
func (c copier) path(ctx context.Context, rel string, isLink bool) error {
	from, to := filepath.Join(c.src, rel), filepath.Join(c.dst, rel)
	if isLink {
		_, err := c.run(ctx, "/bin/cp", "-a", from, to)
		return err
	}
	if _, err := c.run(ctx, "/usr/bin/ditto", "--rsrc", "--extattr", "--acl", from, to); err != nil {
		return err
	}
	return fs.WalkDir(c.source.FS(), rel, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if st.Mode()&(os.ModeSetuid|os.ModeSetgid) == 0 || st.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		got, err := c.target.Lstat(p)
		if err != nil {
			return err
		}
		if st.Mode().Type()&^(os.ModeSetuid|os.ModeSetgid) != got.Mode().Type()&^(os.ModeSetuid|os.ModeSetgid) {
			return fmt.Errorf("cryptex copy changed file type: %s", p)
		}
		want := uint32(st.Sys().(*syscall.Stat_t).Mode) & 07777
		if uint32(got.Sys().(*syscall.Stat_t).Mode)&07777 == want {
			return nil
		}
		node, err := vol.At(c.target, p)
		if err != nil {
			return err
		}
		defer node.Close()
		return node.Chmod(want)
	})
}
