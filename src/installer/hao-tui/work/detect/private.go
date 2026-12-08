package detect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

const (
	unknownOwner = 99 // the owner macOS reports on a volume whose owners it ignores
	adminGroup   = 80 // its members can already become root with sudo
)

// A right in an access list that changes a folder or what is in it.
var writeRights = []string{"write", "append", "add_file", "add_subdirectory", "delete_child", "delete", "writeattr",
	"writeextattr", "writesecurity", "chown"}

// OthersCanChange is the first folder at or above PATH that a user other than root, this one or the one who ran sudo could
// change, said in words; empty when there is none (tools/hao/src/safety.py others_can_change). On a volume that ignores
// ownership it is any folder; else one writable by others, or by a group other than admin, without the sticky bit, one that
// belongs to someone else, or one whose access list lets others write. What root later unpacks and runs from is checked
// with it before anything is downloaded.
func OthersCanChange(ctx context.Context, h engine.Host, path string, euid int) (string, error) {
	allowed := []int{0, euid, unknownOwner}
	if n, err := strconv.Atoi(os.Getenv("SUDO_UID")); err == nil && euid == 0 {
		allowed = append(allowed, n)
	}
	p := path
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = wd + "/" + path // ".." is kept for the system to read
	}
	if _, err := os.Lstat(p); err != nil {
		p = realpath(p)
	}
	for {
		if _, err := os.Lstat(p); err == nil || p == filepath.Dir(p) {
			break
		}
		p = filepath.Dir(p)
	}
	real := realpath(p)
	var v unix.Statfs_t
	if unix.Statfs(real, &v) == nil && v.Flags&unix.MNT_IGNORE_OWNERSHIP != 0 {
		return unix.ByteSliceToString(v.Mntonname[:]) + " lets any user of this Mac change its files", nil
	}
	names, err := onTheWay(p)
	if err != nil {
		return "", err
	}
	chain := []string{real}
	add := func(s string) {
		if !slices.Contains(chain, s) {
			chain = append(chain, s)
		}
	}
	for _, n := range names {
		add(filepath.Dir(n))
	}
	for d := real; d != filepath.Dir(d); {
		d = filepath.Dir(d)
		add(d)
	}
	for _, n := range names {
		var st unix.Stat_t
		if err := unix.Lstat(n, &st); err != nil {
			continue // a link's missing target: the folder that would hold it is in the chain
		}
		if !slices.Contains(allowed, int(st.Uid)) {
			return fmt.Sprintf("%s belongs to another user (uid %d)", n, st.Uid), nil
		}
	}
	for _, folder := range chain {
		var st unix.Stat_t
		if err := unix.Stat(folder, &st); err != nil {
			continue
		}
		sticky := st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&unix.S_ISVTX != 0
		group := st.Mode&0o020 != 0 && st.Gid != adminGroup
		if (st.Mode&0o002 != 0 || group) && !sticky {
			return folder + " can be written by others", nil
		}
		if !slices.Contains(allowed, int(st.Uid)) {
			return fmt.Sprintf("%s belongs to another user (uid %d)", folder, st.Uid), nil
		}
		open, err := aclAllowsWrite(ctx, h, folder)
		if err != nil {
			return "", err
		}
		if open {
			return folder + " has an access list that lets others change it", nil
		}
	}
	return "", nil
}

// realpath is PATH with its links resolved as far as it exists, as Python's os.path.realpath.
func realpath(path string) string {
	rest := ""
	for p := path; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest)
		}
		if p == filepath.Dir(p) {
			return filepath.Clean(path)
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// aclAllowsWrite reports that PATH's access list has an entry that allows a right in writeRights. macOS's ls reads the
// list (it does not follow a link); a list that cannot be read counts as one that allows: the worst is assumed. A list with
// only "deny" entries, as a home folder's, is not one.
func aclAllowsWrite(ctx context.Context, h engine.Host, path string) (bool, error) {
	out, err := h.Run(ctx, "/bin/ls", "-lde", "--", path)
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	if err != nil {
		return true, nil
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	for _, line := range lines[1:] { // " 0: group:everyone deny delete", " 1: user:name inherited allow add_file,search"
		_, entry, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		f := strings.Fields(entry)
		i := slices.Index(f, "allow")
		if i < 1 || i+1 >= len(f) {
			continue
		}
		for _, right := range strings.Split(strings.Join(f[i+1:], ""), ",") {
			if slices.Contains(writeRights, right) {
				return true, nil
			}
		}
	}
	return false, nil
}

// onTheWay is every name the system visits for PATH, links followed one at a time. ".." after a link leaves the folder the
// link leads to, so it is never folded away first. A copy of work/place's, which is not exported.
func onTheWay(path string) ([]string, error) {
	queue := strings.Split(path, "/")
	var out []string
	at, links := "/", 0
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == "" || c == "." {
			continue
		}
		if c == ".." {
			at = filepath.Dir(at)
			continue
		}
		name := filepath.Join(at, c)
		out = append(out, name)
		target, err := os.Readlink(name)
		if err != nil {
			at = name
			continue
		}
		if links++; links > 40 {
			return nil, fmt.Errorf("%s: too many links", path)
		}
		if strings.HasPrefix(target, "/") {
			at = "/"
		}
		queue = append(strings.Split(target, "/"), queue...)
	}
	return out, nil
}
