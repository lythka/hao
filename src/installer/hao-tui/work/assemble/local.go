package assemble

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// LOCAL prepared for one run, as pipeline/stages/golden-assemble.sh prepares it: while the recipes are still scripts they
// need this Mac's copy of the kit's Python, the assembly's own programs, and each recipe's folder. The copies are made
// fresh from the kit each run: nothing left in them from before is ever run. The resume records (the work folders) and
// tmp stay.

// Staging is what a run's LOCAL is made from.
type Staging struct {
	// CheckKit overrides recorded verification for a separately verified older kit or Recovery.
	CheckKit func(context.Context, *work.Report) error
	Kit      *Kit
	Local    string // new or empty, on a disk the assembly does not erase
	Runner   Runner
	// Owner gets the copies when this program is root (root:wheel when both are 0).
	UID, GID int
	// Environ is the environment this program was started in; nil: os.Environ().
	Environ []string
	// Machine is uname -m; empty: this program's own.
	Machine string
}

// Local is a prepared LOCAL folder.
type Local struct {
	Dir      string                                      // LOCAL as the configuration names it: without a space in its path
	Environ  []string                                    // the environment of the build and its recipes
	CheckKit func(context.Context, *work.Report) error   // re-verifies the kit checked by Stage without re-hashing the whole tree
}

var localCopies = []string{"source", "hooks", "post"}

// Stage makes LOCAL ready and keeps this Mac awake until CTX ends.
func (s Staging) Stage(ctx context.Context, rep *work.Report) (*Local, error) {
	owners := kitOwners(s.Kit.Dir)
	check := s.CheckKit
	if check == nil {
		check = files.CheckKit(s.Kit.Dir, owners)
	}
	if err := check(ctx, rep); err != nil {
		return nil, err
	}
	kit, err := os.OpenRoot(s.Kit.Dir)
	if err != nil {
		return nil, err
	}
	defer kit.Close()
	verifiedCheck := s.CheckKit
	if verifiedCheck == nil {
		listSum, lerr := files.Digest(ctx, kit, files.ListName, nil)
		if lerr == nil {
			kitDir := s.Kit.Dir
			verifiedCheck = func(ctx context.Context, _ *work.Report) error {
				if err := files.OthersCanChange(ctx, kitDir, owners); err != nil {
					return err
				}
				r, err := os.OpenRoot(kitDir)
				if err != nil {
					return err
				}
				defer r.Close()
				got, err := files.Digest(ctx, r, files.ListName, nil)
				if err != nil {
					return err
				}
				if got != listSum {
					return files.CheckKit(kitDir, owners)(ctx, nil)
				}
				return nil
			}
		}
	}
	dir := s.Local
	if err := files.OthersCanChange(ctx, dir, owners); err != nil {
		return nil, err
	}
	// Cleanup replaces entire tool folders. Resolve existing symlinks, including
	// in the parent of a work directory that has not been created yet.
	destination, err := resolveWorkDir(dir)
	if err != nil {
		return nil, err
	}
	source, err := resolveWorkDir(s.Kit.Dir)
	if err != nil {
		return nil, err
	}
	if destination == source || strings.HasPrefix(destination, source+"/") || strings.HasPrefix(source, destination+"/") || destination == "/" {
		return nil, fmt.Errorf("the work folder overlaps the kit: %s", dir)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	// Recipe hooks and posts are plain sh: a space in LOCAL's path (a second drive mounts as "HAO 1") would split their
	// unquoted paths. LOCAL is reached through a link without spaces; the files stay where they are.
	if strings.Contains(dir, " ") {
		link, err := os.MkdirTemp("/private/var/tmp", "hao-local.")
		if err != nil {
			return nil, err
		}
		if err := os.Symlink(dir, filepath.Join(link, "local")); err != nil {
			return nil, err
		}
		dir = filepath.Join(link, "local")
		rep.Log(work.Info, "the work folder's path has a space; using "+dir)
	}
	environ := s.Environ
	if environ == nil {
		environ = os.Environ()
	}
	local, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer local.Close()
	for _, name := range append(slices.Clone(localCopies), "py", "site", "recovery-bin") {
		if err := local.RemoveAll(name); err != nil {
			return nil, err
		}
	}
	for _, name := range append(slices.Clone(localCopies), "tmp") {
		if err := local.MkdirAll(name, 0o755); err != nil {
			return nil, err
		}
		if err := local.Chmod(name, 0o755); err != nil {
			return nil, err
		}
	}
	copies := []struct {
		from, to string
		shared   bool
	}{{"assembly-source", "source", false}, {"hooks", "hooks", true}, {"post", "post", true}}
	for _, c := range copies {
		rep.Item(c.to)
		var skip []string
		if c.shared {
			if skip, err = sharedInputs(kit, c.from); err != nil {
				return nil, err
			}
		}
		if err := s.copyTree(ctx, rep, kit, local, c.from, c.to, skip); err != nil {
			return nil, fmt.Errorf("the kit's %s could not be copied: %w", c.from, err)
		}
		// an input a recipe declares read-only is read where it is in the kit
		for _, rel := range skip {
			if err := local.Symlink(filepath.Join(s.Kit.Dir, c.from, rel), path.Join(c.to, rel)); err != nil {
				return nil, err
			}
			rep.Log(work.Info, "read-only shared hook input: "+rel)
		}
	}
	// A Recovery sleeps after about ten minutes without input, and does not come back. caffeinate (in macOS 27's and
	// Tahoe's BaseSystem) watches this program and ends with it.
	awake := Call{Argv: []string{"caffeinate", "-dimsu", "-w", strconv.Itoa(os.Getpid())}, Background: true}
	if _, err := s.Runner.Run(ctx, awake); err != nil {
		rep.Log(work.Warn, "nothing keeps this Mac awake: "+err.Error())
	}
	pathNow := toolPath
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			pathNow = v
		}
	}
	out := &Local{Dir: dir, CheckKit: verifiedCheck}
	set := map[string]string{"TMPDIR": filepath.Join(dir, "tmp"), "PATH": pathNow}
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); set[k] == "" {
			out.Environ = append(out.Environ, kv)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(set)) {
		out.Environ = append(out.Environ, k+"="+set[k])
	}
	return out, nil
}

// sharedInputs are the inputs the recipes below TOP declare read-only (read-from-share.txt), as paths below TOP: they are
// not copied.
func sharedInputs(kit *os.Root, top string) ([]string, error) {
	lists, err := fs.Glob(kit.FS(), path.Join(top, "*/read-from-share.txt"))
	if err != nil {
		return nil, err
	}
	var shared []string
	for _, list := range lists {
		data, err := rootFile(kit, list, 1<<20)
		if err != nil {
			return nil, err
		}
		recipe := path.Base(path.Dir(list))
		for line := range strings.SplitSeq(string(data), "\n") {
			name, _, _ := strings.Cut(line, "#")
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			if strings.HasPrefix(name, "/") || slices.Contains(strings.Split(name, "/"), "..") {
				return nil, fmt.Errorf("%s names an input outside its recipe: %s", list, name)
			}
			shared = append(shared, path.Join(recipe, "inputs", name))
		}
	}
	return shared, nil
}

// copyTree copies FROM of the kit to TO of LOCAL: files with their modes, links as links, never what a link points to.
// SKIP are paths below FROM that stay in the kit.
func (s Staging) copyTree(ctx context.Context, rep *work.Report, kit, local *os.Root, from, to string, skip []string) error {
	return fs.WalkDir(kit.FS(), from, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(name, from), "/")
		if slices.Contains(skip, rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		target := path.Join(to, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := local.MkdirAll(target, 0o755); err != nil {
				return err
			}
			if err := local.Chmod(target, info.Mode().Perm()|0o700); err != nil {
				return err
			}
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := kit.Readlink(name)
			if err != nil {
				return err
			}
			if err := local.Symlink(link, target); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			cloned, cerr := clonePlain(kit, name, local, target, info.Mode().Perm())
			if cerr != nil {
				return cerr
			}
			if cloned {
				rep.Add(info.Size())
			} else {
				src, err := vol.OpenPlain(kit, name)
				if err != nil {
					return err
				}
				dst, err := local.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					src.Close()
					return err
				}
				_, err = work.Copy(ctx, dst, src, rep.Add)
				src.Close()
				if err = errors.Join(err, dst.Chmod(info.Mode().Perm()), dst.Close()); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("%s is no file, folder or link", name)
		}
		return asRoot(func() error {
			n, err := vol.At(local, target)
			if err != nil {
				return err
			}
			defer n.Close()
			return unix.Fchownat(n.Fd(), n.Leaf, s.UID, s.GID, unix.AT_SYMLINK_NOFOLLOW)
		})
	})
}

// clonePlain APFS-clones regular file SRC under KIT to DST under LOCAL without following symlinks.
// Returns (false, nil) when copy-on-write cloning is unsupported across filesystems so the caller falls back to copy.
func clonePlain(kit *os.Root, src string, local *os.Root, dst string, perm fs.FileMode) (bool, error) {
	sn, err := vol.At(kit, src)
	if err != nil {
		return false, err
	}
	defer sn.Close()
	dn, err := vol.At(local, dst)
	if err != nil {
		return false, err
	}
	defer dn.Close()
	if err := unix.Clonefileat(sn.Fd(), sn.Leaf, dn.Fd(), dn.Leaf, unix.CLONE_NOFOLLOW); err != nil {
		if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) ||
			errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return false, nil
		}
		return false, err
	}
	if err := local.Chmod(dst, perm); err != nil {
		return false, err
	}
	return true, nil
}

// resolveWorkDir resolves existing ancestors of a possibly new work directory.
func resolveWorkDir(dir string) (string, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}
	parent, err := resolveWorkDir(filepath.Dir(absolute))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(absolute)), nil
}
