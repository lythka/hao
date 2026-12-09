package tahoe

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// Install installs the entries of ROLE from the donor folder ARTIFACT into ROOT, with the owners, modes, attributes
// and flags its manifest records (src/host-tools/tahoe-donors/make install_native: install-native, install-extensions,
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
	f, err := vol.OpenPlain(art, "manifest.json")
	if err != nil {
		return err
	}
	data, err := vol.ReadAll(f, 1<<30)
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
			if err := vol.Unlock(root, r.Path); err != nil {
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
			src, err := vol.OpenPlain(art, path.Join("payload", role, r.Path))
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
	n, err := vol.At(root, r.Path)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := n.Chown(int(r.UID), int(r.GID)); err != nil {
		return err
	}
	mode, err := strconv.ParseUint(r.Mode, 8, 32)
	if err != nil {
		return fmt.Errorf("mode %q", r.Mode)
	}
	if err := n.Chmod(uint32(mode)); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(r.Xattrs)) {
		value, err := hex.DecodeString(r.Xattrs[name])
		if err != nil {
			return fmt.Errorf("attribute %s is no hexadecimal", name)
		}
		if err := n.Setxattr(name, value, false); err != nil {
			return fmt.Errorf("attribute %s: %w", name, err)
		}
	}
	if r.MtimeNS != nil {
		ts := unix.NsecToTimespec(*r.MtimeNS)
		if err := unix.UtimesNanoAt(n.Fd(), n.Leaf, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	flags, err := strconv.ParseUint(r.Flags, 16, 32)
	if err != nil {
		return fmt.Errorf("flags %q", r.Flags)
	}
	st, err := n.Lstat()
	if err != nil {
		return err
	}
	// as the System copy: the file's own compression state stays, and a firmlink is made by APFS
	return n.Chflags(uint32(flags)&^(vol.UFCompressed|vol.SFFirmlink) | st.Flags&vol.UFCompressed)
}
