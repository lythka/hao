package overlay

import (
	"fmt"
	"os/user"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// Place is a path on one of the image's volumes.
type Place struct{ Volume, Path string }

// Setter makes the two changes that need root for most of what a plan asks: an owner, and flags. AT is where the node
// will be when the step is done, for a record of the calls; the node is where the call is made (a new file gets its
// owner under the name it is written with).
type Setter interface {
	Chown(at Place, n vol.Node, uid, gid int) error
	Chflags(at Place, n vol.Node, flags uint32) error
}

type realSetter struct{}

func (realSetter) Chown(_ Place, n vol.Node, uid, gid int) error   { return n.Chown(uid, gid) }
func (realSetter) Chflags(_ Place, n vol.Node, flags uint32) error { return n.Chflags(flags) }

// Attributes reads and sets what a plan gives a file, folder or link, as livepatch.py's Attributes does. Without root
// (Privileged false) owners and system flags are left as they are and named in the record ("not_set"): such a run is
// never a proof of them.
type Attributes struct {
	Privileged bool
	Set        Setter
	// Host looks a name up on the running system when the target's own tables do not have it; nil: os/user.
	HostUser, HostGroup func(name string) (int, bool)

	users, groups map[string]int
}

// wanted is a Meta with its numbers.
type wanted struct {
	mode     uint32
	uid, gid int
	flags    uint32
	xattrs   []Xattr
	compress bool
}

// table reads NAME (passwd or group) of the first of TOPS that has it at private/etc or etc as a plain file reached
// without a link: {name: id}, the first line of a name winning, as livepatch.py reads it.
func table(name string, tops ...*Volume) map[string]int {
	ids := map[string]int{}
	for _, top := range tops {
		if top == nil {
			continue
		}
		for _, rel := range []string{"private/etc/" + name, "etc/" + name} {
			data, err := top.readFile(rel, 16<<20)
			if err != nil {
				continue
			}
			for _, line := range strings.Split(strings.ToValidUTF8(string(data), "�"), "\n") {
				parts := strings.Split(strings.TrimSuffix(line, "\r"), ":")
				if len(parts) <= 2 || strings.HasPrefix(line, "#") || !digits(parts[2]) {
					continue
				}
				id, err := strconv.Atoi(parts[2])
				if _, had := ids[parts[0]]; err == nil && !had {
					ids[parts[0]] = id
				}
			}
			return ids
		}
	}
	return ids
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// load reads the target's own users and groups: Data's tables when it has them (livepatch.py reads only these), else
// the System's, where macOS keeps them.
func (a *Attributes) load(data, system *Volume) {
	a.users, a.groups = table("passwd", data, system), table("group", data, system)
	if a.Set == nil {
		a.Set = realSetter{}
	}
	if a.HostUser == nil {
		a.HostUser = func(name string) (int, bool) {
			u, err := user.Lookup(name)
			if err != nil {
				return 0, false
			}
			id, err := strconv.Atoi(u.Uid)
			return id, err == nil
		}
	}
	if a.HostGroup == nil {
		a.HostGroup = func(name string) (int, bool) {
			g, err := user.LookupGroup(name)
			if err != nil {
				return 0, false
			}
			id, err := strconv.Atoi(g.Gid)
			return id, err == nil
		}
	}
}

// ids are the uid and gid of OWNER: "user:group" by name or number; "" is root:wheel, and "user" alone is user:user.
func (a *Attributes) ids(owner string) (uid, gid int, err error) {
	if owner == "" {
		owner = "root:wheel"
	}
	name, group, _ := strings.Cut(owner, ":")
	if group == "" {
		group = name
	}
	one := func(s, what string, ids map[string]int, host func(string) (int, bool)) (int, error) {
		if digits(s) {
			id, err := strconv.Atoi(s)
			if err != nil || id > 0x7fffffff {
				return 0, fmt.Errorf("%s %s is no id", what, s)
			}
			return id, nil
		}
		if id, ok := ids[s]; ok {
			return id, nil
		}
		if id, ok := host(s); ok {
			return id, nil
		}
		return 0, fmt.Errorf("unknown %s %s", what, s)
	}
	if uid, err = one(name, "user", a.users, a.HostUser); err != nil {
		return 0, 0, err
	}
	gid, err = one(group, "group", a.groups, a.HostGroup)
	return uid, gid, err
}

func (a *Attributes) wanted(m Meta, defaultMode uint32) (wanted, error) {
	w := wanted{mode: defaultMode, flags: m.Flags, xattrs: m.Xattrs, compress: m.Compress}
	if m.Mode != "" {
		mode, err := strconv.ParseUint(m.Mode, 8, 32)
		if err != nil {
			return w, fmt.Errorf("the mode %q is not octal", m.Mode)
		}
		w.mode = uint32(mode)
	}
	var err error
	w.uid, w.gid, err = a.ids(m.Owner)
	return w, err
}

// installFlags are a node's flags without how it is stored.
func installFlags(st unix.Stat_t) uint32 { return st.Flags &^ vol.UFCompressed }

// clearFlags removes the flags that would stop the node from being replaced or changed, when this run can.
func (a *Attributes) clearFlags(at Place, n vol.Node) error {
	st, err := n.Lstat()
	if err != nil {
		return err
	}
	if have := installFlags(st); have != 0 && (a.Privileged || have&systemFlags == 0) {
		return a.Set.Chflags(at, n, st.Flags&vol.UFCompressed)
	}
	return nil
}

// apply sets W on the node as far as this run can, in livepatch.py's order: flags off, attributes, mode, owner. The
// flags come last and are the caller's to set with setFlags, once a new file has its name: a locked file cannot be
// renamed. It returns the keys this run could not set, and the flags to set.
func (a *Attributes) apply(at Place, n vol.Node, w wanted) (skipped []string, late uint32, err error) {
	st, err := n.Lstat()
	if err != nil {
		return nil, 0, err
	}
	stored := st.Flags & vol.UFCompressed
	if have := installFlags(st); have != 0 && (a.Privileged || have&systemFlags == 0) {
		if err := a.Set.Chflags(at, n, stored); err != nil { // an immutable node's mode and owner cannot change
			return nil, 0, fmt.Errorf("its flags could not be taken off: %w", err)
		}
	}
	skipped = []string{}
	for _, x := range w.xattrs {
		if err := n.Setxattr(x.Name, x.Value, false); err != nil {
			return nil, 0, fmt.Errorf("its extended attribute %s could not be set: %w", x.Name, err)
		}
	}
	if err := n.Chmod(w.mode); err != nil {
		return nil, 0, fmt.Errorf("its mode could not be set: %w", err)
	}
	if a.Privileged {
		if err := a.Set.Chown(at, n, w.uid, w.gid); err != nil {
			return nil, 0, fmt.Errorf("its owner could not be set: %w", err)
		}
	} else if int(st.Uid) != w.uid || int(st.Gid) != w.gid {
		skipped = append(skipped, "uid", "gid")
	}
	late = w.flags
	if w.flags&systemFlags != 0 && !a.Privileged {
		skipped = append(skipped, "flags")
		late = w.flags &^ systemFlags
	}
	if late != 0 {
		late |= stored
	}
	return skipped, late, nil
}

// setFlags sets what apply left for later; 0 is nothing to set.
func (a *Attributes) setFlags(at Place, n vol.Node, late uint32) error {
	if late == 0 {
		return nil
	}
	if err := a.Set.Chflags(at, n, late); err != nil {
		return fmt.Errorf("its flags could not be set: %w", err)
	}
	return nil
}
