package assemble

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	Dir     string   // LOCAL as the configuration names it: without a space in its path
	Environ []string // the environment of the build and its recipes
}

var localCopies = []string{"source", "hooks", "post", "py", "site"}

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
	b := &Build{machine: s.Machine}
	b.defaults()
	pydir, err := PythonDir(b.machine)
	if err != nil {
		return nil, err
	}
	kit, err := os.OpenRoot(s.Kit.Dir)
	if err != nil {
		return nil, err
	}
	defer kit.Close()
	const python = "bin/python3.12"
	if st, err := kit.Stat(path.Join(pydir, python)); err != nil || st.Mode()&0o111 == 0 {
		return nil, fmt.Errorf("the kit has no %s/ CPython", pydir)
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
	for _, name := range localCopies {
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
	}{{"assembly-source", "source", false}, {pydir, "py", false}, {"site", "site", false}, {"hooks", "hooks", true}, {"post", "post", true}}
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
	// Nothing this Python runs may write into the kit, which is checked against its list: hooks start it with -I, which
	// ignores PYTHONDONTWRITEBYTECODE, so the copy itself is told, through the sitecustomize every start of it loads.
	libs, _ := fs.Glob(local.FS(), "py/lib/python3*/site-packages")
	for _, lib := range libs {
		if err := local.WriteFile(path.Join(lib, "sitecustomize.py"), []byte("import sys\nsys.dont_write_bytecode = True\n"), 0o644); err != nil {
			return nil, err
		}
	}
	// The tools the assembly's recipes call that this Mac lacks (a Recovery): wrappers that run the kit's recovery-tools
	// with the kit's Python, first on PATH; the kit's Python is last on PATH.
	if err := local.MkdirAll("recovery-bin", 0o755); err != nil {
		return nil, err
	}
	pathNow := toolPath
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			pathNow = v
		}
	}
	for _, tool := range []string{"install", "shasum", "cmp", "readlink"} {
		_ = local.Remove(path.Join("recovery-bin", tool))
		if onPath(pathNow, tool) {
			continue
		}
		text := fmt.Sprintf("#!/bin/sh\nexec \"%s\" -I -B \"%s\" %s \"$@\"\n", filepath.Join(dir, "py", python), filepath.Join(dir, "source/recovery-tools.py"), tool)
		if err := local.WriteFile(path.Join("recovery-bin", tool), []byte(text), 0o755); err != nil {
			return nil, err
		}
		if err := local.Chmod(path.Join("recovery-bin", tool), 0o755); err != nil {
			return nil, err
		}
		rep.Log(work.Info, "no "+tool+" on this Mac: hao's recovery-tools stands in for it")
	}
	// A Recovery sleeps after about ten minutes without input, and does not come back. caffeinate where the Mac has it,
	// else the kit's recovery-tools; either one watches this program and ends with it.
	pid := strconv.Itoa(os.Getpid())
	awake := Call{Argv: []string{"caffeinate", "-dimsu", "-w", pid}, Background: true}
	if _, err := os.Stat(places["caffeinate"]); err != nil {
		awake = Call{Argv: []string{filepath.Join(dir, "py", python), "-I", "-B", filepath.Join(dir, "source/recovery-tools.py"), "awake", pid},
			Env: map[string]string{"PATH": toolPath}, Background: true}
	}
	if _, err := s.Runner.Run(ctx, awake); err != nil {
		rep.Log(work.Warn, "nothing keeps this Mac awake: "+err.Error())
	}
	out := &Local{Dir: dir}
	set := map[string]string{"TMPDIR": filepath.Join(dir, "tmp"), "PYTHONDONTWRITEBYTECODE": "1", "PYTHONPATH": filepath.Join(dir, "site"),
		"PATH": filepath.Join(dir, "recovery-bin") + ":" + pathNow + ":" + filepath.Join(dir, "py/bin")}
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

func onPath(list, tool string) bool {
	for _, dir := range filepath.SplitList(list) {
		if st, err := os.Stat(filepath.Join(dir, tool)); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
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
			src, err := vol.OpenPlain(kit, name)
			if err != nil {
				return err
			}
			dst, err := local.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				src.Close()
				return err
			}
			_, err = io.Copy(rep.Writer(dst), src)
			src.Close()
			if err = errors.Join(err, dst.Chmod(info.Mode().Perm()), dst.Close()); err != nil {
				return err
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
