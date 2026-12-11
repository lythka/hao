package tahoe

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/work"
)

const (
	flagUFCompressed uint32 = 0x20
	flagSFRestricted uint32 = 0x00080000
	flagSFFirmlink   uint32 = 0x00800000
	flagLocked       uint32 = 0x00020000 | 0x00000002 | flagSFRestricted
)

type rootNode struct {
	dir  *os.File
	leaf string
}

func nodeAt(root *os.Root, rel string) (rootNode, error) {
	rel = path.Clean("/" + rel)[1:]
	if rel == "" {
		dir, err := root.Open(".")
		return rootNode{dir, "."}, err
	}
	parent, leaf := path.Split(rel)
	if parent == "" {
		parent = "."
	}
	dir, err := root.Open(strings.TrimSuffix(parent, "/"))
	if err != nil {
		return rootNode{}, err
	}
	return rootNode{dir, leaf}, nil
}

func (n rootNode) close()  { n.dir.Close() }
func (n rootNode) fd() int { return int(n.dir.Fd()) }
func (n rootNode) lstat() (unix.Stat_t, error) {
	var st unix.Stat_t
	return st, unix.Fstatat(n.fd(), n.leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
}
func (n rootNode) openEvt() (int, error) {
	return unix.Openat(n.fd(), n.leaf, unix.O_EVTONLY|unix.O_SYMLINK|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
}
func (n rootNode) chown(uid, gid int) error {
	return unix.Fchownat(n.fd(), n.leaf, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
}
func (n rootNode) chmod(mode uint32) error {
	return unix.Fchmodat(n.fd(), n.leaf, mode&0o7777, unix.AT_SYMLINK_NOFOLLOW)
}
func (n rootNode) chflags(flags uint32) error {
	fd, err := n.openEvt()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchflags(fd, int(flags))
}
func (n rootNode) setxattr(name string, value []byte) error {
	fd, err := n.openEvt()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fsetxattr(fd, name, value, 0)
}

func openPlainFile(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no plain file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return f, nil
}

func readAllBounded(f *os.File, limit int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, fmt.Errorf("%s is no file of a size hao reads", f.Name())
	}
	data := make([]byte, st.Size())
	n, err := f.ReadAt(data, 0)
	if int64(n) == st.Size() {
		err = nil
	}
	return data[:n], err
}

func unlockRoot(root *os.Root, name string) error {
	one := func(rel string) error {
		n, err := nodeAt(root, rel)
		if err != nil {
			return err
		}
		defer n.close()
		st, err := n.lstat()
		if err != nil || st.Flags&flagLocked == 0 {
			return err
		}
		return n.chflags(st.Flags &^ flagLocked)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return one(name)
	}
	return fs.WalkDir(root.FS(), name, func(rel string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return one(rel)
	})
}

// Install installs the entries of ROLE from the donor folder ARTIFACT into ROOT, with the owners, modes, attributes
// and flags its manifest records (release/host-tools/tahoe-donors/make install_native: install-native, install-extensions,
// install-role and install-driverkit). What a declared top entry replaces is removed first, whole. Every file is
// compared with its sha256 while it is copied, and the payload's file itself is read: a link in its place is refused.
// It runs as root: the owners and the system flags are root's to give.
func Install(ctx context.Context, rep *work.Report, artifact string, root *os.Root, role string) error {
	if artifact == "" {
		return fmt.Errorf("the kit names no donor folder for %s", role)
	}
	art, err := os.OpenRoot(artifact)
	if err != nil {
		return err
	}
	defer art.Close()
	f, err := openPlainFile(art, "manifest.json")
	if err != nil {
		return err
	}
	data, err := readAllBounded(f, 1<<30)
	f.Close()
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("%s: its manifest cannot be read: %w", artifact, err)
	}
	var rows []*record
	for _, r := range m.Entries {
		if r.Role == role {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return errors.New("artifact has no requested donor role: " + role)
	}
	if m.Policy != "" && m.Policy != "replace-maximal-declared-roots" {
		return errors.New("unsupported donor replacement policy")
	}
	if role == "driverkit-cache" {
		for _, family := range m.DriverKit {
			if !slices.ContainsFunc(rows, func(r *record) bool { return r.Path == family }) {
				return errors.New("required DriverKit family missing: " + family)
			}
		}
	}
	for _, r := range rows {
		clean := path.Clean(r.Path)
		if r.Path == "" || strings.HasPrefix(r.Path, "/") || clean == "." || slices.Contains(strings.Split(r.Path, "/"), "..") {
			return errors.New("expected relative donor path: " + r.Path)
		}
		r.Path = clean
	}
	depth := func(p string) int { return strings.Count(p, "/") + 1 }
	slices.SortStableFunc(rows, func(x, y *record) int {
		if d := depth(x.Path) - depth(y.Path); d != 0 {
			return d
		}
		return strings.Compare(x.Path, y.Path)
	})
	var count func(int64)
	if rep != nil {
		count = rep.Add
	}
	declared := map[string]bool{}
	for _, r := range rows {
		declared[r.Path] = true
	}
	for _, r := range rows {
		below := false
		for p := path.Dir(r.Path); p != "."; p = path.Dir(p) {
			below = below || declared[p]
		}
		if below {
			continue
		}
		if err := root.MkdirAll(path.Dir(r.Path), 0o755); err != nil {
			return err
		}
		if _, err := root.Lstat(r.Path); err == nil {
			if err := unlockRoot(root, r.Path); err != nil {
				return err
			}
			if err := root.RemoveAll(r.Path); err != nil {
				return err
			}
		}
	}
	for _, r := range rows {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if err := root.MkdirAll(path.Dir(r.Path), 0o755); err != nil {
			return err
		}
		switch r.Kind {
		case "directory":
			if err := root.MkdirAll(r.Path, 0o755); err != nil {
				return err
			}
		case "symlink":
			if err := root.Symlink(r.LinkTarget, r.Path); err != nil {
				return err
			}
		case "file":
			src, err := openPlainFile(art, path.Join("payload", role, r.Path))
			if err != nil {
				return err
			}
			sum, _, err := work.NewFile(ctx, root, r.Path, 0o644, src, count)
			src.Close()
			if err != nil {
				return err
			}
			if sum != r.SHA256 {
				return errors.New("donor file differs from manifest: " + path.Join(artifact, "payload", role, r.Path))
			}
		default:
			return errors.New("unknown donor entry kind: " + r.Kind)
		}
	}
	for _, r := range slices.Backward(rows) { // what is inside before the folder that holds it
		if err := metadata(root, r); err != nil {
			return fmt.Errorf("/%s: %w", r.Path, err)
		}
	}
	return nil
}

// metadata gives the installed node of R its owner, mode, attributes, time and flags, without following a link.
func metadata(root *os.Root, r *record) error {
	n, err := nodeAt(root, r.Path)
	if err != nil {
		return err
	}
	defer n.close()
	if err := n.chown(int(r.UID), int(r.GID)); err != nil {
		return err
	}
	mode, err := strconv.ParseUint(r.Mode, 8, 32)
	if err != nil {
		return fmt.Errorf("mode %q", r.Mode)
	}
	if err := n.chmod(uint32(mode)); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(r.Xattrs)) {
		value, err := hex.DecodeString(r.Xattrs[name])
		if err != nil {
			return fmt.Errorf("attribute %s is no hexadecimal", name)
		}
		if err := n.setxattr(name, value); err != nil {
			return fmt.Errorf("attribute %s: %w", name, err)
		}
	}
	if r.MtimeNS != nil {
		ts := unix.NsecToTimespec(*r.MtimeNS)
		if err := unix.UtimesNanoAt(n.fd(), n.leaf, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	flags, err := strconv.ParseUint(r.Flags, 16, 32)
	if err != nil {
		return fmt.Errorf("flags %q", r.Flags)
	}
	st, err := n.lstat()
	if err != nil {
		return err
	}
	// as the System copy: the file's own compression state stays, and a firmlink is made by APFS
	return n.chflags(uint32(flags)&^(flagUFCompressed|flagSFFirmlink) | st.Flags&flagUFCompressed)
}
