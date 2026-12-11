package recipe

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/image/place"
)

func processGroupCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// checkedRows are the rows as a build reads them: the first time a row is read it is copied into a private folder of this
// run (clones) and checked as copied, and only that copy is read after. What is checked is what is used.
type checkedRows struct {
	ctx      context.Context
	top      string
	rows     map[string]place.Row
	folder   string
	copies   map[string]string
	expanded map[string]string // rows read from a folder made from them already (the KDK's kexts)
	count    func(int64)
}

// repoRows are the rows of release/inputs/golden/* (only golden/GOLDEN when given), release/inputs/BUILD and
// release/inputs/common; the first folder that has a row wins.
func (t *Tree) repoRows(build, golden string) (map[string]place.Row, error) {
	out := map[string]place.Row{}
	take := func(dir string) error {
		if !isDir(dir) {
			return nil
		}
		rows, err := t.lock(dir)
		if err != nil {
			return err
		}
		for name, r := range rows {
			if _, there := out[name]; !there {
				out[name] = r
			}
		}
		return nil
	}
	goldens := t.path("release", "inputs", "golden")
	if golden != "" {
		if err := take(filepath.Join(goldens, golden)); err != nil {
			return nil, err
		}
	} else if entries, err := os.ReadDir(goldens); err == nil {
		for _, d := range entries {
			if err := take(filepath.Join(goldens, d.Name())); err != nil {
				return nil, err
			}
		}
	}
	for _, d := range []string{build, "common"} {
		if err := take(t.path("release", "inputs", d)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *checkedRows) Names() []string {
	names := slices.Collect(maps.Keys(c.rows))
	for n := range c.expanded {
		if _, there := c.rows[n]; !there {
			names = append(names, n)
		}
	}
	return names
}

func (c *checkedRows) Without(row string) []string {
	if _, ok := c.expanded[row]; ok {
		return nil
	}
	return c.rows[row].Without()
}

func (c *checkedRows) Path(row string) (string, bool, error) {
	if p, ok := c.expanded[row]; ok {
		return p, true, nil
	}
	if p, ok := c.copies[row]; ok {
		return p, true, nil
	}
	r, ok := c.rows[row]
	if !ok {
		return "", false, nil
	}
	if _, err := os.Lstat(r.Path); err != nil {
		return "", false, nil
	}
	dest := filepath.Join(c.folder, row, filepath.Base(r.Path))
	if err := os.Mkdir(filepath.Join(c.folder, row), 0o700); err != nil {
		return "", false, err
	}
	if err := c.stage(r, dest); err != nil {
		_ = os.RemoveAll(filepath.Join(c.folder, row))
		return "", false, err
	}
	c.copies[row] = dest
	return dest, true, nil
}

// stage copies R to DEST as before a check (cp -Rpc: clones, times and permission bits), gives the copy to this user
// without access entries, and checks it: its sha256 and its check lines. A row without a sha256 is copied only when it is
// part of this tree, which the commit pins.
func (c *checkedRows) stage(r place.Row, dest string) error {
	_, err := c.stageWithSums(r, dest, false)
	return err
}

func (c *checkedRows) stageWithSums(r place.Row, dest string, collect bool) (map[string]string, error) {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("row %s: "+format, append([]any{r.Name}, a...)...)
	}
	if r.SHA256 == "-" && !c.inCheckout(r.Path) {
		return nil, bad("it has no sha256")
	}
	st, err := os.Stat(r.Path)
	if err != nil {
		return nil, bad("%s is not there", r.Path)
	}
	if err := place.Owned(r.Path, os.Geteuid()); err != nil {
		return nil, bad("%v", err)
	}
	flag := "-pc"
	if st.IsDir() {
		flag = "-Rpc"
	}
	if out, err := processGroupCmd(c.ctx, "/bin/cp", flag, r.Path, dest).CombinedOutput(); err != nil {
		if c.ctx.Err() != nil {
			return nil, context.Cause(c.ctx)
		}
		return nil, bad("copying %s failed: %s", r.Path, strings.TrimSpace(string(out)))
	}
	got, err := os.Lstat(dest)
	if err != nil || got.Mode()&fs.ModeSymlink != 0 || got.IsDir() != st.IsDir() {
		return nil, bad("the copy of %s is not what it was", r.Path)
	}
	if err := c.own(dest, got.IsDir()); err != nil {
		return nil, bad("%v", err)
	}
	// a file row's sha256 covers its bytes only: no set-id bit, and no one else may write it
	if err := os.Chmod(dest, fs.FileMode(modeBits(got.Mode())&0o755)); err != nil {
		return nil, err
	}
	var sums map[string]string
	if collect {
		sums, err = r.At(dest).CheckWithSums(c.ctx, c.count)
	} else {
		err = r.At(dest).Check(c.ctx, c.count)
	}
	if err != nil {
		if c.ctx.Err() != nil {
			return nil, context.Cause(c.ctx)
		}
		// the row's own words, with the row's place in them, not the copy's
		return nil, fmt.Errorf("%s", strings.ReplaceAll(err.Error(), dest, r.Path))
	}
	return sums, nil
}

func (c *checkedRows) inCheckout(p string) bool {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	top, err := filepath.EvalSymlinks(c.top)
	if err != nil {
		return false
	}
	store, err := filepath.EvalSymlinks(filepath.Join(c.top, "store"))
	if err != nil {
		store = filepath.Join(top, "store")
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(real, top+sep) && !strings.HasPrefix(real, store+sep)
}

// own gives PATH and everything under it to this user and group, with no access control entry: no other owner or entry of
// the source survives into a copy.
func (c *checkedRows) own(path string, tree bool) error {
	uid, gid := os.Geteuid(), os.Getegid()
	err := filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			return &fs.PathError{Op: "lstat", Path: p, Err: err}
		}
		if int(st.Uid) != uid || int(st.Gid) != gid {
			return os.Lchown(p, uid, gid)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// chmod -R -N follows a link, so every entry but the links is cleared; a link carries no data
	cmd := processGroupCmd(c.ctx, "/bin/chmod", "-h", "-N", path)
	if tree {
		cmd = processGroupCmd(c.ctx, "/usr/bin/find", path, "!", "-type", "l", "-exec", "/bin/chmod", "-N", "{}", "+")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: its access control entries could not be removed: %s", path, strings.TrimSpace(string(out)))
	}
	return nil
}

// privateDir is a new folder in PARENT for copies: this user's alone (mode 0700, no access entry).
func privateDir(ctx context.Context, parent string) (string, error) {
	d, err := os.MkdirTemp(parent, ".stage-")
	if err != nil {
		return "", err
	}
	if out, err := processGroupCmd(ctx, "/bin/chmod", "-h", "-N", d).CombinedOutput(); err != nil {
		_ = os.RemoveAll(d)
		return "", fmt.Errorf("%s: its access control entries could not be removed: %s", d, strings.TrimSpace(string(out)))
	}
	var st unix.Stat_t
	var v unix.Statfs_t
	if err := unix.Lstat(d, &st); err != nil {
		_ = os.RemoveAll(d)
		return "", err
	}
	// a volume mounted without ownership reports every entry's owner as uid 99; accepted there
	mine := int(st.Uid) == os.Geteuid() || st.Uid == 99 && unix.Statfs(d, &v) == nil && v.Flags&unix.MNT_IGNORE_OWNERSHIP != 0
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || !mine || st.Mode&0o7777 != 0o700 {
		_ = os.RemoveAll(d)
		return "", fmt.Errorf("%s: the staging folder is not private", d)
	}
	return d, nil
}

// StageRow makes and checks a new copy of row in a private staging directory.
// Neither a partial copy nor an existing destination may be used.
func StageRow(ctx context.Context, top string, r place.Row, dest string, count func(int64)) error {
	_, err := StageRowWithSums(ctx, top, r, dest, count)
	return err
}

// StageRowWithSums stages and verifies row like StageRow and also returns the verified file SHA-256 map
// (relative to dest, or "" for a single-file row) computed while checking the staged copy.
func StageRowWithSums(ctx context.Context, top string, r place.Row, dest string, count func(int64)) (map[string]string, error) {
	if count == nil {
		count = func(int64) {}
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s is already there", dest)
	}
	dir, err := privateDir(ctx, filepath.Dir(dest))
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	copy := filepath.Join(dir, "row")
	staging := checkedRows{ctx: ctx, top: top, count: count}
	sums, err := staging.stageWithSums(r, copy, true)
	if err != nil {
		return nil, err
	}
	if err := unix.RenamexNp(copy, dest, unix.RENAME_EXCL); err != nil {
		return nil, err
	}
	return sums, nil
}
