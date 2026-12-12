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

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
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

// PlanInstall validates a read-only Tahoe donor artifact's manifest.json for ROLE and returns
// a deterministic, sorted TahoeInstallPlan without touching any mounted target root.
func PlanInstall(art *os.Root, role string) (*producer.TahoeInstallPlan, error) {
	f, err := openPlainFile(art, "manifest.json")
	if err != nil {
		return nil, err
	}
	data, err := readAllBounded(f, 1<<30)
	f.Close()
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: its manifest cannot be read: %w", art.Name(), err)
	}
	var rows []*record
	for _, r := range m.Entries {
		if r.Role == role {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil, errors.New("artifact has no requested donor role: " + role)
	}
	if m.Policy != "" && m.Policy != "replace-maximal-declared-roots" {
		return nil, errors.New("unsupported donor replacement policy")
	}
	if role == "driverkit-cache" {
		for _, family := range m.DriverKit {
			if !slices.ContainsFunc(rows, func(r *record) bool { return r.Path == family }) {
				return nil, errors.New("required DriverKit family missing: " + family)
			}
		}
	}
	for _, r := range rows {
		clean := path.Clean(r.Path)
		if r.Path == "" || strings.HasPrefix(r.Path, "/") || clean == "." || slices.Contains(strings.Split(r.Path, "/"), "..") {
			return nil, errors.New("expected relative donor path: " + r.Path)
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
	declared := map[string]bool{}
	for _, r := range rows {
		declared[r.Path] = true
	}
	var replaceRoots []string
	for _, r := range rows {
		below := false
		for p := path.Dir(r.Path); p != "."; p = path.Dir(p) {
			below = below || declared[p]
		}
		if !below {
			replaceRoots = append(replaceRoots, r.Path)
		}
	}
	entries := make([]producer.TahoeInstallEntry, 0, len(rows))
	for _, r := range rows {
		mode, err := strconv.ParseUint(r.Mode, 8, 32)
		if err != nil {
			return nil, fmt.Errorf("/%s: mode %q", r.Path, r.Mode)
		}
		flags, err := strconv.ParseUint(r.Flags, 16, 32)
		if err != nil {
			return nil, fmt.Errorf("/%s: flags %q", r.Path, r.Flags)
		}
		var xattrs map[string][]byte
		if len(r.Xattrs) > 0 {
			xattrs = make(map[string][]byte, len(r.Xattrs))
			for _, name := range slices.Sorted(maps.Keys(r.Xattrs)) {
				val, err := hex.DecodeString(r.Xattrs[name])
				if err != nil {
					return nil, fmt.Errorf("/%s: attribute %s is no hexadecimal", r.Path, name)
				}
				xattrs[name] = val
			}
		}
		entries = append(entries, producer.TahoeInstallEntry{
			Path:       r.Path,
			Kind:       r.Kind,
			LinkTarget: r.LinkTarget,
			SHA256:     r.SHA256,
			UID:        r.UID,
			GID:        r.GID,
			Mode:       uint32(mode),
			Flags:      uint32(flags),
			MtimeNS:    r.MtimeNS,
			Xattrs:     xattrs,
		})
	}
	return &producer.TahoeInstallPlan{
		Role:         role,
		ReplaceRoots: replaceRoots,
		Entries:      entries,
	}, nil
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
	plan, err := PlanInstall(art, role)
	if err != nil {
		return err
	}
	var count func(int64)
	if rep != nil {
		count = rep.Add
	}
	for _, rel := range plan.ReplaceRoots {
		if err := root.MkdirAll(path.Dir(rel), 0o755); err != nil {
			return err
		}
		if _, err := root.Lstat(rel); err == nil {
			if err := unlockRoot(root, rel); err != nil {
				return err
			}
			if err := root.RemoveAll(rel); err != nil {
				return err
			}
		}
	}
	for _, e := range plan.Entries {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if err := root.MkdirAll(path.Dir(e.Path), 0o755); err != nil {
			return err
		}
		switch e.Kind {
		case "directory":
			if err := root.MkdirAll(e.Path, 0o755); err != nil {
				return err
			}
		case "symlink":
			if err := root.Symlink(e.LinkTarget, e.Path); err != nil {
				return err
			}
		case "file":
			src, err := openPlainFile(art, path.Join("payload", role, e.Path))
			if err != nil {
				return err
			}
			sum, _, err := work.NewFile(ctx, root, e.Path, 0o644, src, count)
			src.Close()
			if err != nil {
				return err
			}
			if sum != e.SHA256 {
				return errors.New("donor file differs from manifest: " + path.Join(artifact, "payload", role, e.Path))
			}
		default:
			return errors.New("unknown donor entry kind: " + e.Kind)
		}
	}
	for _, e := range slices.Backward(plan.Entries) {
		if err := metadataEntry(root, e); err != nil {
			return fmt.Errorf("/%s: %w", e.Path, err)
		}
	}
	return nil
}

func metadataEntry(root *os.Root, e producer.TahoeInstallEntry) error {
	n, err := nodeAt(root, e.Path)
	if err != nil {
		return err
	}
	defer n.close()
	if err := n.chown(int(e.UID), int(e.GID)); err != nil {
		return err
	}
	if err := n.chmod(e.Mode); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(e.Xattrs)) {
		if err := n.setxattr(name, e.Xattrs[name]); err != nil {
			return fmt.Errorf("attribute %s: %w", name, err)
		}
	}
	if e.MtimeNS != nil {
		ts := unix.NsecToTimespec(*e.MtimeNS)
		if err := unix.UtimesNanoAt(n.fd(), n.leaf, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	st, err := n.lstat()
	if err != nil {
		return err
	}
	return n.chflags(e.Flags&^(flagUFCompressed|flagSFFirmlink) | st.Flags&flagUFCompressed)
}
