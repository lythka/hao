package root

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/core/vol"
	"github.com/lythka/hao/internal/core/work"
)

var (
	errBadRecoveryPath = errors.New("invalid recovery path")
	recoveryHashRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	recoveryFlagBits   = map[string]uint32{
		"nodump":     0x00000001,
		"uchg":       0x00000002,
		"hidden":     0x00008000,
		"schg":       0x00020000,
		"sunlnk":     0x00040000,
		"restricted": vol.SFRestricted,
	}
)

const (
	recoverySystemFlags uint32 = 0xffff0000
	maxRecoveryManifest int64  = 64 << 20
)

type recoveryMeta struct {
	mode     uint32
	owner    string
	flags    uint32
	xattrs   map[string][]byte
	compress bool
}

type recoveryDir struct {
	rel  string
	meta recoveryMeta
}

type recoveryFile struct {
	rel      string
	sha256   string
	meta     recoveryMeta
	filesDir string
}

type recoveryLink struct {
	rel    string
	target string
	meta   recoveryMeta
}

func checkRecoveryPath(rel string) error {
	if rel == "" || strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return fmt.Errorf("%w: %q", errBadRecoveryPath, rel)
	}
	if !filepath.IsLocal(rel) || path.Clean(rel) != rel || rel == "." {
		return fmt.Errorf("%w: %q", errBadRecoveryPath, rel)
	}
	return nil
}

func parseRecoveryMeta(o *pyjson.Object, defaultMode uint32) (recoveryMeta, error) {
	m := recoveryMeta{mode: defaultMode, owner: "root:wheel"}
	if s, ok := o.Get("mode").(string); ok && s != "" {
		v, err := strconv.ParseUint(s, 8, 32)
		if err != nil {
			return m, fmt.Errorf("mode %q is not octal", s)
		}
		m.mode = uint32(v)
	}
	if s, ok := o.Get("owner").(string); ok && s != "" {
		m.owner = s
	}
	if b, ok := o.Get("compress").(bool); ok {
		m.compress = b
	}
	if raw := o.Get("flags"); raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return m, errors.New("flags is not a list")
		}
		for _, item := range list {
			name, ok := item.(string)
			if !ok {
				return m, errors.New("flag is not a string")
			}
			bit, exists := recoveryFlagBits[name]
			if !exists {
				return m, fmt.Errorf("unknown flag %q", name)
			}
			m.flags |= bit
		}
	}
	if raw := o.Get("xattrs"); raw != nil {
		xo, ok := raw.(*pyjson.Object)
		if !ok {
			return m, errors.New("xattrs is not an object")
		}
		m.xattrs = map[string][]byte{}
		for _, k := range xo.Keys() {
			enc, ok := xo.Get(k).(string)
			if !ok {
				return m, fmt.Errorf("xattr %s is not a string", k)
			}
			dec, err := base64.StdEncoding.DecodeString(enc)
			if err != nil {
				return m, fmt.Errorf("xattr %s: %w", k, err)
			}
			m.xattrs[k] = dec
		}
	}
	return m, nil
}

func resolveRecoveryOwner(owner string, users, groups map[string]int) (uid, gid int, err error) {
	if owner == "" {
		owner = "root:wheel"
	}
	u, g, _ := strings.Cut(owner, ":")
	if g == "" {
		g = u
	}
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	lookup := func(s, kind string, tbl map[string]int, host func(string) (int, bool)) (int, error) {
		if digits(s) {
			id, err := strconv.Atoi(s)
			if err != nil || id > 0x7fffffff {
				return 0, fmt.Errorf("%s %q is not an id", kind, s)
			}
			return id, nil
		}
		if id, ok := tbl[s]; ok {
			return id, nil
		}
		if id, ok := host(s); ok {
			return id, nil
		}
		return 0, fmt.Errorf("unknown %s %q", kind, s)
	}
	uid, err = lookup(u, "user", users, func(s string) (int, bool) {
		usr, err := user.Lookup(s)
		if err != nil {
			return 0, false
		}
		id, err := strconv.Atoi(usr.Uid)
		return id, err == nil
	})
	if err != nil {
		return 0, 0, err
	}
	gid, err = lookup(g, "group", groups, func(s string) (int, bool) {
		grp, err := user.LookupGroup(s)
		if err != nil {
			return 0, false
		}
		id, err := strconv.Atoi(grp.Gid)
		return id, err == nil
	})
	return uid, gid, err
}

func readRecoveryIDTable(top *os.File, name string) map[string]int {
	ids := map[string]int{}
	for _, rel := range []string{"private/etc/" + name, "etc/" + name} {
		n, err := vol.Inside(top, rel)
		if err != nil {
			continue
		}
		f, err := n.OpenFile()
		n.Close()
		if err != nil {
			continue
		}
		data, err := vol.ReadAll(f, 16<<20)
		f.Close()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.ToValidUTF8(string(data), ""), "\n") {
			parts := strings.Split(strings.TrimSuffix(line, "\r"), ":")
			if len(parts) <= 2 || strings.HasPrefix(line, "#") {
				continue
			}
			id, err := strconv.Atoi(parts[2])
			if _, exists := ids[parts[0]]; err == nil && !exists {
				ids[parts[0]] = id
			}
		}
		return ids
	}
	return ids
}

// applyRecoveryDirs installs validated recovery payload folders onto mount using confined core/vol writes.
func applyRecoveryDirs(ctx context.Context, dirs []string, mount string, tool func(context.Context, ...string) error) (int, error) {
	if len(dirs) == 0 {
		return 0, nil
	}
	var allDirs []recoveryDir
	var allFiles []recoveryFile
	var allLinks []recoveryLink
	seenDir := map[string]bool{}
	seenFile := map[string]string{}
	seenLink := map[string]bool{}

	for _, dir := range dirs {
		mf, err := os.OpenFile(filepath.Join(dir, "manifest.json"), os.O_RDONLY|unix.O_NOFOLLOW, 0)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", dir, err)
		}
		raw, rerr := vol.ReadAll(mf, maxRecoveryManifest)
		_ = mf.Close()
		if rerr != nil {
			return 0, fmt.Errorf("%s: %w", dir, rerr)
		}
		if !utf8.Valid(raw) {
			return 0, fmt.Errorf("%s: manifest is not UTF-8", dir)
		}
		v, err := pyjson.Decode(raw)
		if err != nil {
			return 0, fmt.Errorf("%s: manifest is not JSON: %w", dir, err)
		}
		o, ok := v.(*pyjson.Object)
		if !ok {
			return 0, fmt.Errorf("%s: manifest is not an object", dir)
		}
		if n, _ := o.Get("format").(json.Number); n.String() != "1" {
			return 0, fmt.Errorf("%s: not a recovery manifest (format 1)", dir)
		}
		pack, _ := o.Get("pack").(string)
		phase, _ := o.Get("phase").(string)
		if pack == "" || (phase != "installer" && phase != "live-capable") {
			return 0, fmt.Errorf("%s: invalid recovery manifest pack/phase", dir)
		}
		if rawDirs, ok := o.Get("dirs").(*pyjson.Object); ok {
			keys := slices.Clone(rawDirs.Keys())
			slices.Sort(keys)
			for _, k := range keys {
				if err := checkRecoveryPath(k); err != nil {
					return 0, err
				}
				mo, ok := rawDirs.Get(k).(*pyjson.Object)
				if !ok {
					return 0, fmt.Errorf("%s: dir %s is not an object", dir, k)
				}
				meta, err := parseRecoveryMeta(mo, 0o755)
				if err != nil {
					return 0, fmt.Errorf("%s: dir %s: %w", dir, k, err)
				}
				if !seenDir[k] {
					seenDir[k] = true
					allDirs = append(allDirs, recoveryDir{rel: k, meta: meta})
				}
			}
		}
		filesObj, ok := o.Get("files").(*pyjson.Object)
		if !ok {
			return 0, fmt.Errorf("%s: manifest missing files object", dir)
		}
		fkeys := slices.Clone(filesObj.Keys())
		slices.Sort(fkeys)
		for _, k := range fkeys {
			if err := checkRecoveryPath(k); err != nil {
				return 0, err
			}
			if prev, dup := seenFile[k]; dup {
				return 0, fmt.Errorf("%s is in packs %s and %s", k, prev, pack)
			}
			seenFile[k] = pack
			mo, ok := filesObj.Get(k).(*pyjson.Object)
			if !ok {
				return 0, fmt.Errorf("%s: file %s is not an object", dir, k)
			}
			sha, _ := mo.Get("sha256").(string)
			if !recoveryHashRe.MatchString(sha) {
				return 0, fmt.Errorf("%s: %s has no valid sha256", dir, k)
			}
			meta, err := parseRecoveryMeta(mo, 0o644)
			if err != nil {
				return 0, fmt.Errorf("%s: %s: %w", dir, k, err)
			}
			allFiles = append(allFiles, recoveryFile{rel: k, sha256: sha, meta: meta, filesDir: filepath.Join(dir, "files")})
		}
		if rawLinks, ok := o.Get("links").(*pyjson.Object); ok {
			lkeys := slices.Clone(rawLinks.Keys())
			slices.Sort(lkeys)
			for _, k := range lkeys {
				if err := checkRecoveryPath(k); err != nil {
					return 0, err
				}
				mo, ok := rawLinks.Get(k).(*pyjson.Object)
				if !ok {
					return 0, fmt.Errorf("%s: link %s is not an object", dir, k)
				}
				target, _ := mo.Get("target").(string)
				if target == "" || len(target) > 1023 {
					return 0, fmt.Errorf("%s: link %s has invalid target", dir, k)
				}
				meta, err := parseRecoveryMeta(mo, 0o777)
				if err != nil {
					return 0, fmt.Errorf("%s: link %s: %w", dir, k, err)
				}
				seenLink[k] = true
				allLinks = append(allLinks, recoveryLink{rel: k, target: target, meta: meta})
			}
		}
	}

	// Verify every source file exists as a regular non-symlink file and matches its declared sha256 before writing.
	fileBytes := make([][]byte, len(allFiles))
	for i, rf := range allFiles {
		srcRoot, err := os.OpenRoot(rf.filesDir)
		if err != nil {
			return 0, fmt.Errorf("%s: could not be read: %w", rf.rel, err)
		}
		srcTop, err := vol.Top(srcRoot)
		if err != nil {
			_ = srcRoot.Close()
			return 0, fmt.Errorf("%s: could not be read: %w", rf.rel, err)
		}
		n, err := vol.Inside(srcTop, rf.rel)
		if err != nil {
			_ = srcTop.Close()
			_ = srcRoot.Close()
			return 0, fmt.Errorf("%s: could not be read: %w", rf.rel, err)
		}
		f, err := n.OpenFile()
		n.Close()
		_ = srcTop.Close()
		_ = srcRoot.Close()
		if err != nil {
			return 0, fmt.Errorf("%s: could not be read: %w", rf.rel, err)
		}
		data, rerr := vol.ReadAll(f, maxBytes)
		_ = f.Close()
		if rerr != nil {
			return 0, fmt.Errorf("%s: could not be read: %w", rf.rel, rerr)
		}
		if got := work.SHA256(data); got != rf.sha256 {
			return 0, fmt.Errorf("%s: sha256 mismatch (got %s, want %s)", rf.rel, got, rf.sha256)
		}
		fileBytes[i] = data
	}

	mountRoot, err := os.OpenRoot(mount)
	if err != nil {
		return 0, err
	}
	defer mountRoot.Close()
	top, err := vol.Top(mountRoot)
	if err != nil {
		return 0, err
	}
	defer top.Close()

	privileged := os.Geteuid() == 0
	users := readRecoveryIDTable(top, "passwd")
	groups := readRecoveryIDTable(top, "group")

	applyAttrs := func(n vol.Node, m recoveryMeta, isLink bool) (lateFlags uint32, notSet bool, err error) {
		uid, gid, err := resolveRecoveryOwner(m.owner, users, groups)
		if err != nil {
			return 0, false, err
		}
		st, err := n.Lstat()
		if err != nil {
			return 0, false, err
		}
		stored := st.Flags & vol.UFCompressed
		if have := st.Flags &^ vol.UFCompressed; have != 0 && (privileged || have&recoverySystemFlags == 0) {
			if err := n.Chflags(stored); err != nil {
				return 0, false, err
			}
		}
		if !isLink {
			for k, v := range m.xattrs {
				if err := n.Setxattr(k, v, false); err != nil {
					return 0, false, err
				}
			}
			if err := n.Chmod(m.mode); err != nil {
				return 0, false, err
			}
		}
		if privileged {
			if err := n.Chown(uid, gid); err != nil {
				return 0, false, err
			}
		} else if int(st.Uid) != uid || int(st.Gid) != gid {
			notSet = true
		}
		lateFlags = m.flags
		if m.flags&recoverySystemFlags != 0 && !privileged {
			notSet = true
			lateFlags = m.flags &^ recoverySystemFlags
		}
		if lateFlags != 0 {
			lateFlags |= stored
		}
		return lateFlags, notSet, nil
	}

	mkdirPath := func(rel string, mode uint32) error {
		if rel == "" {
			return nil
		}
		fd, err := unix.FcntlInt(top.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return err
		}
		cur := os.NewFile(uintptr(fd), ".")
		defer func() {
			if cur != nil {
				_ = cur.Close()
			}
		}()
		parts := strings.Split(rel, "/")
		for i, seg := range parts {
			next, err := vol.Child(cur, seg)
			if err == nil {
				_ = cur.Close()
				cur = next
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s: %w", strings.Join(parts[:i+1], "/"), err)
			}
			m := uint32(0o755)
			if i == len(parts)-1 {
				m = mode
			}
			if err := unix.Mkdirat(int(cur.Fd()), seg, m); err != nil {
				return fmt.Errorf("mkdir %s: %w", strings.Join(parts[:i+1], "/"), err)
			}
			next, err = vol.Child(cur, seg)
			if err != nil {
				return err
			}
			_ = cur.Close()
			cur = next
		}
		return nil
	}

	// 1. Directories
	slices.SortFunc(allDirs, func(a, b recoveryDir) int { return strings.Compare(a.rel, b.rel) })
	for _, d := range allDirs {
		if err := mkdirPath(d.rel, d.meta.mode); err != nil {
			return 0, err
		}
		n, err := vol.Inside(top, d.rel)
		if err != nil {
			return 0, err
		}
		late, _, aerr := applyAttrs(n, d.meta, false)
		if aerr == nil && late != 0 {
			aerr = n.Chflags(late)
		}
		n.Close()
		if aerr != nil {
			return 0, aerr
		}
	}

	// 2. Files
	bad := 0
	for i, rf := range allFiles {
		parent, leaf := "", rf.rel
		if idx := strings.LastIndexByte(rf.rel, '/'); idx >= 0 {
			parent, leaf = rf.rel[:idx], rf.rel[idx+1:]
		}
		if err := mkdirPath(parent, 0o755); err != nil {
			return 0, err
		}
		dir, err := vol.Enter(top, parent)
		if err != nil {
			return 0, err
		}
		var rnd [8]byte
		_, _ = rand.Read(rnd[:])
		tmpLeaf := ".hao-rec-" + hex.EncodeToString(rnd[:])
		if rf.meta.compress && tool != nil {
			srcAbs := filepath.Join(rf.filesDir, filepath.FromSlash(rf.rel))
			dstAbs := filepath.Join(mount, filepath.FromSlash(parent), tmpLeaf)
			if err := tool(ctx, "/usr/bin/ditto", "--hfsCompression", srcAbs, dstAbs); err != nil {
				_ = dir.Close()
				return 0, err
			}
		} else {
			fd, err := unix.Openat(int(dir.Fd()), tmpLeaf, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, rf.meta.mode&0o7777)
			if err != nil {
				_ = dir.Close()
				return 0, err
			}
			f := os.NewFile(uintptr(fd), tmpLeaf)
			_, werr := f.Write(fileBytes[i])
			cerr := f.Close()
			if werr != nil || cerr != nil {
				_ = unix.Unlinkat(int(dir.Fd()), tmpLeaf, 0)
				_ = dir.Close()
				return 0, errors.Join(werr, cerr)
			}
		}
		tmpNode := vol.Node{Dir: dir, Leaf: tmpLeaf}
		late, notSet, aerr := applyAttrs(tmpNode, rf.meta, false)
		if aerr != nil {
			_ = unix.Unlinkat(int(dir.Fd()), tmpLeaf, 0)
			_ = dir.Close()
			return 0, aerr
		}
		if notSet {
			bad++
		}
		targetNode := vol.Node{Dir: dir, Leaf: leaf}
		if st, serr := targetNode.Lstat(); serr == nil {
			if have := st.Flags &^ vol.UFCompressed; have != 0 && (privileged || have&recoverySystemFlags == 0) {
				_ = targetNode.Chflags(st.Flags & vol.UFCompressed)
			}
		}
		if err := unix.Renameat(int(dir.Fd()), tmpLeaf, int(dir.Fd()), leaf); err != nil {
			_ = unix.Unlinkat(int(dir.Fd()), tmpLeaf, 0)
			_ = dir.Close()
			return 0, err
		}
		if late != 0 {
			if err := targetNode.Chflags(late); err != nil {
				_ = dir.Close()
				return 0, err
			}
		}
		_ = dir.Close()
	}

	// 3. Symlinks
	for _, rl := range allLinks {
		parent, leaf := "", rl.rel
		if idx := strings.LastIndexByte(rl.rel, '/'); idx >= 0 {
			parent, leaf = rl.rel[:idx], rl.rel[idx+1:]
		}
		if err := mkdirPath(parent, 0o755); err != nil {
			return 0, err
		}
		dir, err := vol.Enter(top, parent)
		if err != nil {
			return 0, err
		}
		targetNode := vol.Node{Dir: dir, Leaf: leaf}
		kind, err := targetNode.Kind()
		if err != nil {
			_ = dir.Close()
			return 0, err
		}
		if kind == unix.S_IFDIR {
			_ = dir.Close()
			return 0, fmt.Errorf("%s is a directory", rl.rel)
		}
		if kind == unix.S_IFLNK {
			_ = unix.Unlinkat(int(dir.Fd()), leaf, 0)
		} else if kind != 0 {
			_ = dir.Close()
			return 0, fmt.Errorf("%s is a file where recovery puts a link", rl.rel)
		}
		if err := unix.Symlinkat(rl.target, int(dir.Fd()), leaf); err != nil {
			_ = dir.Close()
			return 0, err
		}
		late, notSet, aerr := applyAttrs(targetNode, rl.meta, true)
		if aerr == nil && late != 0 {
			aerr = targetNode.Chflags(late)
		}
		_ = dir.Close()
		if aerr != nil {
			return 0, aerr
		}
		if notSet {
			bad++
		}
	}

	if bad > 0 {
		return 0, fmt.Errorf("owners or flags were not set on %d Recovery files", bad)
	}
	return len(allFiles) + len(allLinks), nil
}
