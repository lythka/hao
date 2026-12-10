package overlay

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// Installer installs recipes' steps of one plan onto the volumes of one image.
type Installer struct {
	Plan    *Plan
	Files   *Volume            // the staged files: FILES/<path>
	Pack    *patch.Pack        // optional verified patches.haop pack for direct patch application
	Volumes map[string]*Volume // "system" always; "data" and "esp" when they are mounted
	// Attr decides what needs root; nil: this process's own user decides, and the calls are real.
	Attr *Attributes
	// Tool runs one of macOS's programs (ditto, for a file stored compressed); nil: it is started directly.
	Tool func(ctx context.Context, argv ...string) error

	// fault is asked before each change a test may want to fail at: POINT is "copy", "rename" or "made".
	fault func(point, path string) error
}

// ditto compresses a file as tar -x stores a member that was archived compressed.
const ditto = "/usr/bin/ditto"

// run is one recipe's turn.
type run struct {
	*Installer
	ctx     context.Context
	rep     *work.Report
	step    *Step
	attr    *Attributes
	links   []string // the image's firmlinks
	known   bool
	made    map[string][]string // volume: the folders this run made on it, in the order it made them
	record  *Record
	wrote   int    // files and links in place
	at      string // the path being worked on
	writing bool   // the checks are done: from here the volumes change
}

func (r *run) add(n int64) {
	if r.rep != nil {
		r.rep.Add(n)
	}
}

func (r *run) item(name string) {
	r.at = name
	if r.rep != nil {
		r.rep.Item(name)
	}
}

// stop is a refusal or failure of this recipe's turn, with what is on the volumes now.
func (r *run) stop(why string, err error) error {
	var s *work.Stop
	if errors.As(err, &s) {
		return err
	}
	if err != nil && why == "" {
		why = err.Error()
	}
	if cause := context.Cause(r.ctx); cause != nil && errors.Is(err, cause) {
		why = "it was stopped"
	}
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		why += ": the volume is full"
	}
	total := len(r.step.Files) + len(r.step.Links)
	left := fmt.Sprintf("nothing of %s was written", r.step.Name)
	what := fmt.Sprintf("the files of %s were not installed", r.step.Name)
	if r.at != "" && r.writing {
		what = fmt.Sprintf("installing %s stopped at %s", r.step.Name, r.at)
		why = strings.TrimPrefix(why, r.at+": ")
	}
	if r.wrote > 0 || r.started() || errors.As(err, new(inPlace)) {
		left = fmt.Sprintf("%d of %d files of %s are in place, each complete; every other one is as it was", r.wrote, total, r.step.Name)
		if r.at != "" {
			left = fmt.Sprintf("%d of %d files of %s are in place, each complete; %s and every one after it is as it was", r.wrote, total, r.step.Name, r.at)
		}
		var placed inPlace
		if errors.As(err, &placed) {
			left = fmt.Sprintf("%d of %d files of %s are in place, each complete; %s is the new file too, without all of its flags; every one after it is as it was",
				r.wrote, total, r.step.Name, r.at)
		}
		folders := 0
		for _, made := range r.made {
			folders += len(made)
		}
		if folders > 0 {
			left += fmt.Sprintf("; %d folders were made", folders)
		}
	}
	return &work.Stop{What: what, Why: why, Left: left, Err: err,
		Do: []string{"build the image again from its start: a recipe's files go onto the system the recipes before it left"}}
}

// inPlace is a failure after a file got its name: the place holds the new file.
type inPlace struct{ error }

func (e inPlace) Unwrap() error { return e.error }

// started reports whether this run has changed a volume.
func (r *run) started() bool {
	for _, made := range r.made {
		if len(made) > 0 {
			return true
		}
	}
	return len(r.record.Folders) > 0
}

func (in *Installer) open(recipe string) (*run, error) {
	r := &run{Installer: in, made: map[string][]string{}, record: &Record{Recipe: recipe}}
	refuse := func(why string) error {
		return &work.Stop{What: fmt.Sprintf("the files of %s were not installed", recipe), Why: why, Left: "nothing of " + recipe + " was written"}
	}
	if in.Plan == nil {
		return nil, refuse("a fault in hao: no install plan was read")
	}
	r.step = in.Plan.Step(recipe)
	if r.step == nil || r.step.Mode != "overlay" {
		return nil, refuse(recipe + " is not installed from the overlays in this plan")
	}
	if in.Volumes[System] == nil {
		return nil, refuse("the System volume is not mounted")
	}
	for key, v := range in.Volumes {
		if v == nil {
			continue
		}
		if err := v.enter(); err != nil {
			return nil, refuse(fmt.Sprintf("the %s volume cannot be entered: %v", key, err))
		}
	}
	return r, nil
}

func (in *Installer) leave() {
	for _, v := range in.Volumes {
		if v != nil {
			v.leave()
		}
	}
	if in.Files != nil {
		in.Files.leave()
	}
}

// Check refuses RECIPE's turn when one of its declared preconditions does not hold: a path that has to be there on its
// volume, or must not be. It returns the paths it checked. Install checks them too.
func (in *Installer) Check(ctx context.Context, recipe string) ([]string, error) {
	r, err := in.open(recipe)
	defer in.leave()
	if err != nil {
		return nil, err
	}
	r.ctx = ctx
	return r.preconditions()
}

// preconditions looks at each path the way a path is read on the running system: links inside the volume are followed,
// and one that leads out of it is an error (golden-overlays.py followed it onto the build Mac's own disk).
func (r *run) preconditions() ([]string, error) {
	var checked []string
	for _, c := range r.step.Preconditions {
		v := r.Volumes[c.Volume]
		if v == nil {
			return nil, r.stop(fmt.Sprintf("no %s volume given for its precondition on %s", c.Volume, c.Path), nil)
		}
		_, err := v.Root.Lstat(c.Path)
		there := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTDIR) {
			return nil, r.stop(fmt.Sprintf("%s cannot be looked at on the %s volume", c.Path, c.Volume), err)
		}
		if there != c.Present {
			state := "missing"
			if there {
				state = "there"
			}
			return nil, r.stop(fmt.Sprintf("%s is %s: %s", c.Path, state, c.Why), nil)
		}
		checked = append(checked, c.Path)
	}
	return checked, nil
}

// volume is the mounted volume KEY for PATH, which the image's own firmlinks have to put there when it is Data: the
// plan was made from a System that may have had other firmlinks.
func (r *run) volume(key, path string) (*Volume, error) {
	v := r.Volumes[key]
	if v == nil {
		return nil, fmt.Errorf("%s: no %s volume given", path, key)
	}
	if key != Data {
		return v, nil
	}
	if !r.known {
		return nil, fmt.Errorf("%s: planned on Data, but the image has no usr/share/firmlinks", path)
	}
	if !slices.ContainsFunc(r.links, func(f string) bool { return path == f || strings.HasPrefix(path, f+"/") }) {
		return nil, fmt.Errorf("%s: planned on Data, but no firmlink of this image covers it", path)
	}
	return v, nil
}

// Install installs RECIPE's step: its folders, files and links, as golden-overlays.py install does. Everything that can
// be checked is checked before the first change. It returns the record of what it did.
func (in *Installer) Install(ctx context.Context, rep *work.Report, recipe string) (*Record, error) {
	r, err := in.open(recipe)
	defer in.leave()
	if err != nil {
		return nil, err
	}
	r.ctx, r.rep = ctx, rep
	if _, err := r.preconditions(); err != nil {
		return nil, err
	}
	r.attr = in.Attr
	if r.attr == nil {
		r.attr = &Attributes{Privileged: os.Geteuid() == 0}
	}
	r.attr.load(in.Volumes[Data], in.Volumes[System])
	if in.Volumes[Data] != nil {
		if r.links, r.known, err = firmlinks(in.Volumes[System]); err != nil {
			return nil, r.stop("", err)
		}
	}
	total, err := r.check()
	if err != nil {
		return nil, r.stop("", err)
	}
	if rep != nil {
		rep.Phase("Writing", total)
	}
	r.writing = true
	if err := r.write(); err != nil {
		return nil, r.stop("", err)
	}
	r.at = ""
	if rep != nil {
		rep.Note(fmt.Sprintf("%d files, each read back; %d folders made", len(r.record.Files), len(r.record.Folders)))
	}
	return r.record, nil
}

// check is everything that can be refused before the first change: volumes, owners, each staged file's sha256, and the
// file that has to be there where no earlier file of this step replaces it. It returns the bytes to write.
func (r *run) check() (int64, error) {
	s := r.step
	for _, d := range s.Dirs {
		if d.Volume != "" && d.Volume != ESP {
			v, err := r.volume(d.Volume, d.Path)
			if err != nil {
				return 0, err
			}
			switch kind, err := probe(v, d.Path); {
			case err != nil:
				return 0, err
			case kind == unix.S_IFLNK:
				return 0, fmt.Errorf("%s is a link: a patch never writes through one", d.Path)
			case kind != 0 && kind != unix.S_IFDIR:
				return 0, fmt.Errorf("%s is not a folder here", d.Path)
			}
		}
		if _, err := r.attr.wanted(d.Meta, 0o755); err != nil {
			return 0, fmt.Errorf("%s: %w", d.Path, err)
		}
	}
	for _, name := range s.Folders {
		if v := r.Volumes[s.dirs[name].Volume]; v != nil {
			if kind, err := probe(v, name); err != nil || (kind != 0 && kind != unix.S_IFDIR) {
				if err == nil {
					err = fmt.Errorf("%s is not a folder here", name)
				}
				return 0, err
			}
		}
	}
	if _, _, err := r.attr.ids(""); err != nil { // a folder made above a file is root:wheel
		return 0, err
	}
	for _, l := range s.Links {
		v, err := r.volume(l.Volume, l.Path)
		if err != nil {
			return 0, err
		}
		kind, err := probe(v, l.Path)
		if err != nil {
			return 0, err
		}
		if kind == unix.S_IFDIR {
			return 0, fmt.Errorf("%s: a folder is there: a link is never put in its place", l.Path)
		}
		if s.strictLinks && kind != 0 && kind != unix.S_IFLNK {
			return 0, fmt.Errorf("%s is a file or folder where the manifest puts a link: not replacing it", l.Path)
		}
		if _, _, err := r.attr.ids(l.Owner); err != nil {
			return 0, fmt.Errorf("%s: %w", l.Path, err)
		}
	}
	if len(s.Files) == 0 {
		return 0, nil
	}
	if r.Files != nil {
		if err := r.Files.enter(); err != nil {
			return 0, fmt.Errorf("the staged files cannot be read: %w", err)
		}
	}
	var total int64
	sizes := make([]int64, len(s.Files))
	for i, f := range s.Files {
		v, err := r.volume(f.Volume, f.Path)
		if err != nil {
			return 0, err
		}
		if kind, err := probe(v, f.Path); err != nil || kind == unix.S_IFDIR {
			if err == nil {
				err = fmt.Errorf("%s: a folder is there, and a file is never put in a folder's place", f.Path)
			}
			return 0, err
		}
		if _, err := r.attr.wanted(f.Meta, 0o644); err != nil {
			return 0, fmt.Errorf("%s: %w", f.Path, err)
		}
		if f.FromPack() {
			_, outSize, err := r.resolvePackChain(f)
			if err != nil {
				return 0, err
			}
			sizes[i] = outSize
			total += outSize
			continue
		}
		srcVol := f.from
		if srcVol == nil {
			srcVol = r.Files
		}
		if srcVol == nil {
			return 0, errors.New("a fault in hao: no folder of staged files was given")
		}
		if err := srcVol.enter(); err != nil {
			return 0, fmt.Errorf("the staged files cannot be read: %w", err)
		}
		src, err := r.staged(f)
		if err != nil {
			return 0, err
		}
		st, err := src.Stat()
		src.Close()
		if err != nil {
			return 0, err
		}
		sizes[i] = st.Size()
		total += st.Size()
	}
	if r.rep != nil {
		r.rep.Phases(2)
		r.rep.Phase("Checking", total)
	}
	checkBase := make([]bool, len(s.Files))
	written := map[string]bool{} // volume and path of the files before this one
	for i, f := range s.Files {
		if f.Base != nil && !written[f.Volume+"\x00"+f.Base.Path] {
			checkBase[i] = true
		}
		written[f.Volume+"\x00"+f.Path] = true
	}
	errs := make([]error, len(s.Files))
	if len(s.Files) > 1 {
		g, gctx := errgroup.WithContext(r.ctx)
		g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
		for i, f := range s.Files {
			g.Go(func() error {
				if err := context.Cause(gctx); err != nil {
					return err
				}
				if !f.FromPack() {
					src, err := r.staged(f)
					if err != nil {
						errs[i] = err
						return err
					}
					sum, n, err := hashOpen(gctx, src, r.add)
					src.Close()
					if err != nil {
						errs[i] = fmt.Errorf("%s: the staged file cannot be read: %w", f.Path, err)
						return errs[i]
					}
					if sum != f.SHA256 || n != sizes[i] {
						errs[i] = fmt.Errorf("%s: the staged file does not match the plan's sha256", f.Path)
						return errs[i]
					}
				}
				if checkBase[i] {
					if err := r.base(r.Volumes[f.Volume], f); err != nil {
						errs[i] = err
						return err
					}
				}
				return nil
			})
		}
		if gerr := g.Wait(); gerr != nil {
			for _, e := range errs {
				if e != nil {
					return 0, e
				}
			}
			return 0, gerr
		}
	} else {
		for i, f := range s.Files {
			r.item(f.Path)
			if !f.FromPack() {
				src, err := r.staged(f)
				if err != nil {
					return 0, err
				}
				sum, n, err := hashOpen(r.ctx, src, r.add)
				src.Close()
				if err != nil {
					return 0, fmt.Errorf("%s: the staged file cannot be read: %w", f.Path, err)
				}
				if sum != f.SHA256 || n != sizes[i] {
					return 0, fmt.Errorf("%s: the staged file does not match the plan's sha256", f.Path)
				}
			}
			if checkBase[i] {
				if err := r.base(r.Volumes[f.Volume], f); err != nil {
					return 0, err
				}
			}
		}
	}
	r.at = ""
	return total, nil
}

// probe looks at REL of V as it is now, before anything is written: what kind of thing is there (0: nothing, or a
// folder above it is still to be made). A link or a file where a folder above it should be is an error.
func probe(v *Volume, rel string) (uint32, error) {
	n, err := v.node(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, notThrough(err)
	}
	defer n.Close()
	return n.Kind()
}

// staged opens the staged file of F: a plain file below its staged folder, reached without a link.
func (r *run) staged(f File) (*os.File, error) {
	src := f.from
	if src == nil {
		src = r.Files
	}
	n, err := src.node(f.Path)
	if err != nil {
		return nil, fmt.Errorf("%s: its staged file cannot be reached: %w", f.Path, err)
	}
	defer n.Close()
	file, err := n.OpenFile()
	if err != nil {
		return nil, fmt.Errorf("%s: its staged file cannot be read: %w", f.Path, err)
	}
	return file, nil
}

// base refuses F when the file it was made from, or replaces, is not the one that is there now.
func (r *run) base(v *Volume, f File) error {
	have := "None"
	n, err := v.node(f.Base.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return notThrough(err)
	default:
		sum, err := hashAt(r.ctx, n, nil)
		n.Close()
		if err != nil {
			return fmt.Errorf("%s cannot be read: %w", f.Base.Path, err)
		}
		if sum != "" {
			have = sum
		}
	}
	if have == f.Base.SHA256 {
		return nil
	}
	kind := " (it replaces that file whole, and only that file: refusing)"
	if f.Base.Edited {
		kind = " (an edit of that file: refusing)"
	}
	return fmt.Errorf("%s is %s here; the overlay was made from %s%s", f.Base.Path, have, f.Base.SHA256, kind)
}

// notThrough words an error of the strict way to a path.
func notThrough(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		switch {
		case errors.Is(err, vol.ErrLink):
			return fmt.Errorf("%s is a link: a patch never writes through one", pe.Path)
		case errors.Is(err, vol.ErrNotFolder):
			return fmt.Errorf("%s is not a folder here", pe.Path)
		}
	}
	return err
}

func tempName(prefix, name string) (string, error) {
	random := make([]byte, 6)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	if len(prefix)+len(name)+13 > 255 { // a name near the longest a volume takes: the random part alone
		return prefix + hex.EncodeToString(random), nil
	}
	return prefix + name + "." + hex.EncodeToString(random), nil
}

// folders opens the folder that holds REL of V (REL itself with ITSELF), making each missing one on the way, parents
// first, with the attributes the step's "dirs" give it, else 0755 root:wheel. A new folder gets its name once it has its
// attributes. With PLAIN (the EFI partition) a folder is only made.
func (r *run) folders(key string, v *Volume, rel string, itself, plain bool) (*os.File, error) {
	parts := strings.Split(rel, "/")
	if !itself {
		parts = parts[:len(parts)-1]
	}
	fd, err := unix.FcntlInt(v.top.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), ".")
	for i, name := range parts {
		sub := strings.Join(parts[:i+1], "/")
		next, err := vol.Child(dir, name)
		if errors.Is(err, fs.ErrNotExist) {
			if err = r.mkdir(key, dir, name, sub, plain); err == nil {
				next, err = vol.Child(dir, name)
			}
		}
		dir.Close()
		if err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				pe.Path = sub
			}
			return nil, notThrough(err)
		}
		dir = next
	}
	return dir, nil
}

func (r *run) mkdir(key string, dir *os.File, name, sub string, plain bool) (err error) {
	if err := context.Cause(r.ctx); err != nil {
		return err
	}
	if plain {
		return unix.Mkdirat(int(dir.Fd()), name, 0o777)
	}
	meta := Meta{Mode: "0755"}
	if d := r.step.dirs[sub]; d != nil {
		meta = d.Meta
	}
	want, err := r.attr.wanted(meta, 0o755)
	if err != nil {
		return err
	}
	tmp, err := tempName(".hao-dir-", name)
	if err != nil {
		return err
	}
	if err := unix.Mkdirat(int(dir.Fd()), tmp, 0o777); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			unix.Unlinkat(int(dir.Fd()), tmp, unix.AT_REMOVEDIR)
		}
	}()
	_, late, err := r.attr.apply(Place{key, sub}, vol.Node{Dir: dir, Leaf: tmp}, want)
	if err != nil {
		return fmt.Errorf("%s: %w", sub, err)
	}
	if r.fault != nil {
		if err := r.fault("mkdir", sub); err != nil {
			return err
		}
	}
	// only onto a free name: a folder somebody else made meanwhile is not taken over
	err = unix.RenameatxNp(int(dir.Fd()), tmp, int(dir.Fd()), name, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) {
		if _, serr := (vol.Node{Dir: dir, Leaf: name}).Lstat(); errors.Is(serr, unix.ENOENT) {
			err = unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), name)
		}
	}
	if err != nil {
		return err
	}
	r.made[key] = append(r.made[key], sub)
	if err := r.attr.setFlags(Place{key, sub}, vol.Node{Dir: dir, Leaf: name}, late); err != nil {
		return fmt.Errorf("%s: %w", sub, err)
	}
	return nil
}

// write does the step in golden-overlays.py's order: the folders of "dirs", the attributes of the declared folders that
// are there, the files, the links, then the dates of folders.
func (r *run) write() error {
	s := r.step
	for _, d := range s.Dirs { // parents first: every folder its archive holds, empty or not
		if d.Volume == "" || d.Volume == ESP {
			continue
		}
		r.item(d.Path)
		v, err := r.volume(d.Volume, d.Path)
		if err != nil {
			return err
		}
		dir, err := r.folders(d.Volume, v, d.Path, true, false)
		if err != nil {
			return err
		}
		dir.Close()
	}
	for _, name := range s.Folders { // a declared folder, an archive's folder: its attributes, even if it was there
		r.item(name)
		d := s.dirs[name]
		v := r.Volumes[d.Volume]
		if v == nil {
			return fmt.Errorf("%s: no %s volume given", name, d.Volume)
		}
		n, err := v.node(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return notThrough(err)
		}
		kind, err := n.Kind()
		if err == nil && kind != 0 && kind != unix.S_IFDIR {
			err = fmt.Errorf("%s is not a folder here", name)
		}
		if err == nil && kind == unix.S_IFDIR {
			var want wanted
			if want, err = r.attr.wanted(d.Meta, 0o755); err == nil {
				var late uint32
				if _, late, err = r.attr.apply(Place{d.Volume, name}, n, want); err == nil {
					err = r.attr.setFlags(Place{d.Volume, name}, n, late)
				}
				r.record.Folders = append(r.record.Folders, name)
			}
		}
		n.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if r.canParallelFiles(s.Files) {
		if err := r.writeFilesParallel(s.Files); err != nil {
			return err
		}
	} else {
		for _, f := range s.Files {
			r.item(f.Path)
			if err := context.Cause(r.ctx); err != nil {
				return err
			}
			entry, err := r.file(f)
			if err != nil {
				return err
			}
			r.record.Files = append(r.record.Files, entry)
			r.wrote++
		}
	}
	for _, l := range s.Links { // an unpacked archive's symbolic links
		r.item(l.Path)
		if err := context.Cause(r.ctx); err != nil {
			return err
		}
		entry, err := r.link(l)
		if err != nil {
			return err
		}
		r.record.Links = append(r.record.Links, entry)
		r.wrote++
	}
	r.at = ""
	deepestFirst := func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")), strings.Compare(a, b))
	}
	date := func(key, name string) error {
		d := s.dirs[name]
		if d == nil || d.Mtime == nil {
			return nil
		}
		n, err := r.Volumes[key].node(name)
		if err != nil {
			return notThrough(err)
		}
		defer n.Close()
		return setMtime(n, *d.Mtime)
	}
	keys := make([]string, 0, len(r.made))
	for key := range r.made {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys { // an archive folder's date, once its files are in, as tar -x leaves it
		created := slices.Clone(r.made[key])
		slices.SortFunc(created, deepestFirst)
		for _, name := range slices.Compact(created) {
			if err := date(key, name); err != nil {
				return fmt.Errorf("%s: its date could not be set: %w", name, err)
			}
		}
		r.record.Folders = append(r.record.Folders, r.made[key]...)
	}
	var kept []string // an archive folder that was there: its date, last
	for _, name := range s.Folders {
		d := s.dirs[name]
		if d.Set && d.Mtime != nil && !slices.Contains(r.made[d.Volume], name) {
			kept = append(kept, name)
		}
	}
	slices.SortStableFunc(kept, deepestFirst)
	for _, name := range kept {
		if err := date(s.dirs[name].Volume, name); err != nil {
			return fmt.Errorf("%s: its date could not be set: %w", name, err)
		}
	}
	return nil
}

func setMtime(n vol.Node, t unix2) error {
	ts := unix.Timespec{Sec: t.Sec, Nsec: t.Nsec}
	return unix.UtimesNanoAt(n.Fd(), n.Leaf, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}

// canParallelFiles reports whether FILES can be installed concurrently without altering
// ordering semantics, fault-injection hooks, or custom test Setter call logs.
func (r *run) canParallelFiles(files []File) bool {
	if len(files) <= 1 || r.fault != nil {
		return false
	}
	if _, isReal := r.attr.Set.(realSetter); !isReal {
		return false
	}
	targets := make(map[string]bool, len(files))
	for _, f := range files {
		key := f.Volume + "\x00" + f.Path
		if targets[key] {
			return false // duplicate destination path in one step: preserve sequential order
		}
		targets[key] = true
	}
	for _, f := range files {
		if f.Base != nil && f.Base.Path != f.Path && targets[f.Volume+"\x00"+f.Base.Path] {
			return false // cross-file base dependency within this step
		}
	}
	return true
}

// writeFilesParallel pre-creates any missing parent folders serially (keeping r.made deterministic),
// then installs disjoint files across up to 8 workers and appends their records in exact manifest order.
func (r *run) writeFilesParallel(files []File) error {
	for _, f := range files {
		v, err := r.volume(f.Volume, f.Path)
		if err != nil {
			return err
		}
		dir, err := r.folders(f.Volume, v, f.Path, false, f.Volume == ESP)
		if err != nil {
			return err
		}
		dir.Close()
	}
	entries := make([]FileRecord, len(files))
	done := make([]bool, len(files))
	errs := make([]error, len(files))
	g, gctx := errgroup.WithContext(r.ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
	for i, f := range files {
		g.Go(func() error {
			if err := context.Cause(gctx); err != nil {
				return err
			}
			entry, err := r.file(f)
			if err != nil {
				errs[i] = err
				return err
			}
			entries[i] = entry
			done[i] = true
			return nil
		})
	}
	gerr := g.Wait()
	for i := range files {
		if done[i] {
			r.record.Files = append(r.record.Files, entries[i])
			r.wrote++
		}
	}
	if gerr != nil {
		for i, e := range errs {
			if e != nil {
				r.at = files[i].Path
				return e
			}
		}
		return gerr
	}
	return nil
}

// copyTemp writes SRC to the new file TMP of DIR and returns its sha256. The name is made exclusively and never
// through a link.
func (r *run) copyTemp(dir *os.File, tmp, path string, src io.Reader) (string, error) {
	fd, err := unix.Openat(int(dir.Fd()), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return "", err
	}
	out := os.NewFile(uintptr(fd), tmp)
	var w io.Writer = out
	if r.fault != nil {
		w = faulty{out, func() error { return r.fault("copy", path) }}
	}
	sum, _, err := work.CopyHash(r.ctx, w, src, r.add)
	return sum, errors.Join(err, out.Close())
}

// faulty asks a test's fault before each write.
type faulty struct {
	io.Writer
	ask func() error
}

func (f faulty) Write(b []byte) (int, error) {
	if err := f.ask(); err != nil {
		return 0, err
	}
	return f.Writer.Write(b)
}

// singleInputSource exposes one verified base file as patch.InputName for direct pack application.
type singleInputSource struct {
	r    io.ReaderAt
	size int64
}

func (s singleInputSource) Open(name string) (io.ReaderAt, int64, error) {
	if name == patch.InputName {
		return s.r, s.size, nil
	}
	return nil, 0, fmt.Errorf("direct pack apply only supports %q source, not %q", patch.InputName, name)
}

// resolvePackChain verifies that every recipe in F.PatchRecipes exists in r.Pack starting from
// F.Base.SHA256, uses only patch.InputName, and produces F.SHA256.
func (r *run) resolvePackChain(f File) ([]*patch.Patch, int64, error) {
	if r.Pack == nil {
		return nil, 0, fmt.Errorf("%s: plan requires patches.haop, but no patch pack was opened", f.Path)
	}
	if f.Base == nil {
		return nil, 0, fmt.Errorf("%s: direct pack patch requires a base file", f.Path)
	}
	cur := f.Base.SHA256
	chain := make([]*patch.Patch, 0, len(f.PatchRecipes))
	for _, rec := range f.PatchRecipes {
		p, err := r.Pack.Find(rec, f.Path, cur)
		if err != nil {
			return nil, 0, fmt.Errorf("%s (%s): %w", f.Path, rec, err)
		}
		e := p.Entry()
		for _, s := range e.Sources {
			if s.Name != patch.InputName {
				return nil, 0, fmt.Errorf("%s (%s): direct apply cannot read extra source %q", f.Path, rec, s.Name)
			}
		}
		chain = append(chain, p)
		cur = e.Output.SHA256
	}
	if cur != f.SHA256 {
		return nil, 0, fmt.Errorf("%s: patches.haop chain produces %s, plan expects %s", f.Path, cur, f.SHA256)
	}
	return chain, chain[len(chain)-1].Entry().Output.Size, nil
}

// applyPackTemp applies F's verified patches.haop chain onto the existing base file on V and streams
// the final result into the new exclusive temp file TMP of DIR, returning its sha256.
func (r *run) applyPackTemp(v *Volume, dir *os.File, tmp string, f File) (string, error) {
	chain, _, err := r.resolvePackChain(f)
	if err != nil {
		return "", err
	}
	baseNode, err := v.node(f.Base.Path)
	if err != nil {
		return "", notThrough(err)
	}
	baseFile, err := baseNode.OpenFile()
	baseNode.Close()
	if err != nil {
		return "", fmt.Errorf("%s: base file cannot be read: %w", f.Base.Path, err)
	}
	defer baseFile.Close()
	st, err := baseFile.Stat()
	if err != nil {
		return "", err
	}

	fd, err := unix.Openat(int(dir.Fd()), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return "", err
	}
	out := os.NewFile(uintptr(fd), tmp)
	var w io.Writer = out
	if r.fault != nil {
		w = faulty{out, func() error { return r.fault("copy", f.Path) }}
	}

	var curR io.ReaderAt = baseFile
	curSize := st.Size()
	var sum string
	for i, p := range chain {
		p.Count = r.add
		src := singleInputSource{r: curR, size: curSize}
		if i == len(chain)-1 {
			res, perr := p.Apply(r.ctx, src, w)
			if perr != nil {
				_ = out.Close()
				return "", perr
			}
			sum = res.SHA256
			break
		}
		var buf bytes.Buffer
		if _, perr := p.Apply(r.ctx, src, &buf); perr != nil {
			_ = out.Close()
			return "", perr
		}
		next := buf.Bytes()
		curR, curSize = bytes.NewReader(next), int64(len(next))
	}
	return sum, out.Close()
}

// file installs one file and returns its entry of the record.
func (r *run) file(f File) (entry FileRecord, err error) {
	v, err := r.volume(f.Volume, f.Path)
	if err != nil {
		return entry, err
	}
	fail := func(err error) (FileRecord, error) { return FileRecord{}, fmt.Errorf("%s: %w", f.Path, err) }
	var src *os.File
	if !f.FromPack() {
		src, err = r.staged(f)
		if err != nil {
			return entry, err
		}
		defer src.Close()
	}
	if f.Base != nil { // again, now that the files before it are in
		if err := r.base(v, f); err != nil {
			return entry, err
		}
	}
	esp := f.Volume == ESP
	dir, err := r.folders(f.Volume, v, f.Path, false, esp)
	if err != nil {
		return entry, err
	}
	defer dir.Close()
	leaf := f.Path[strings.LastIndexByte(f.Path, '/')+1:]
	target := vol.Node{Dir: dir, Leaf: leaf}
	kind, err := target.Kind()
	if err != nil {
		return fail(err)
	}
	if kind == unix.S_IFDIR {
		return fail(errors.New("a folder is there, and a file is never put in a folder's place"))
	}
	before, err := hashAt(r.ctx, target, nil)
	if err != nil {
		return fail(err)
	}
	entry = FileRecord{Path: f.Path, Volume: f.Volume, After: f.SHA256, NotSet: []string{}}
	if before != "" {
		entry.Before = &before
	}
	tmp, err := tempName(".hao-patch-", leaf)
	if err != nil {
		return fail(err)
	}
	remove := []string{tmp}
	defer func() {
		for _, name := range remove {
			unix.Unlinkat(int(dir.Fd()), name, 0)
		}
	}()
	var sum string
	if f.FromPack() {
		sum, err = r.applyPackTemp(v, dir, tmp, f)
	} else {
		sum, err = r.copyTemp(dir, tmp, f.Path, src)
	}
	if err != nil {
		return fail(err)
	}
	if sum != f.SHA256 {
		return fail(errors.New("the staged file does not match the plan's sha256: it changed after it was checked"))
	}
	var late uint32
	if esp { // FAT: no owners, modes or flags
		entry.NotSet = []string{"mode", "owner", "flags"}
		if st, err := target.Lstat(); err == nil && kind == unix.S_IFREG {
			// where the partition is a plain folder (a test), the file keeps its mode as golden-overlays.py's copy in place does
			_ = (vol.Node{Dir: dir, Leaf: tmp}).Chmod(uint32(st.Mode))
		}
	} else {
		want, err := r.attr.wanted(f.Meta, 0o644)
		if err != nil {
			return fail(err)
		}
		if want.compress {
			packed, stored, err := r.compress(v, dir, f.Path, tmp)
			if packed != "" {
				remove = append(remove, packed)
			}
			if err != nil {
				return fail(err)
			}
			if packed != "" {
				tmp = packed
			}
			entry.NotSet = append(entry.NotSet, stored...)
		}
		var skipped []string
		if skipped, late, err = r.attr.apply(Place{f.Volume, f.Path}, vol.Node{Dir: dir, Leaf: tmp}, want); err != nil {
			return fail(err)
		}
		entry.NotSet = append(entry.NotSet, skipped...)
		if f.Mtime != nil {
			if err := setMtime(vol.Node{Dir: dir, Leaf: tmp}, *f.Mtime); err != nil {
				return fail(fmt.Errorf("its date could not be set: %w", err))
			}
		}
	}
	// what is about to get the name is read back first: the place never holds bytes that were not compared
	made := vol.Node{Dir: dir, Leaf: tmp}
	after, err := hashAt(r.ctx, made, nil)
	if err != nil {
		return fail(err)
	}
	if after != f.SHA256 {
		if after == "" {
			after = "None"
		}
		return fail(fmt.Errorf("wrote %s, expected %s", after, f.SHA256))
	}
	written, err := made.Lstat()
	if err != nil {
		return fail(err)
	}
	if r.fault != nil {
		if err := r.fault("rename", f.Path); err != nil {
			return fail(err)
		}
	}
	if kind != 0 && !esp {
		if err := r.attr.clearFlags(Place{f.Volume, f.Path}, target); err != nil {
			return fail(fmt.Errorf("the flags of the file that is there could not be taken off: %w", err))
		}
	}
	if err := unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), leaf); err != nil {
		return fail(err)
	}
	// from here the new file is in its place
	if err := r.attr.setFlags(Place{f.Volume, f.Path}, target, late); err != nil {
		return fail(inPlace{err})
	}
	if now, err := target.Lstat(); err != nil || now.Ino != written.Ino || now.Dev != written.Dev {
		return fail(inPlace{errors.New("something else replaced the new file at once")})
	}
	if r.fault != nil {
		if err := r.fault("made", f.Path); err != nil {
			return fail(err)
		}
	}
	return entry, nil
}

// compress stores TMP of DIR compressed, its bytes unchanged, under a second name it returns. ditto takes paths only,
// so its copy is opened from the folder's descriptor afterwards and compared: a copy that went anywhere else is not
// found there. Without ditto the file stays as it is and "compressed" is named as not set.
func (r *run) compress(v *Volume, dir *os.File, path, tmp string) (packed string, stored []string, err error) {
	if st, err := os.Stat(ditto); err != nil || !st.Mode().IsRegular() {
		return "", []string{"compressed"}, nil
	}
	if v.Path == "" {
		return "", nil, errors.New("a fault in hao: a file is stored compressed and the volume's mount point was not given")
	}
	packed = tmp + ".z"
	if _, err := (vol.Node{Dir: dir, Leaf: packed}).Lstat(); !errors.Is(err, unix.ENOENT) {
		return "", nil, fmt.Errorf("%s is in the way", packed)
	}
	folder := filepath.Join(v.Path, filepath.FromSlash(path[:strings.LastIndexByte(path, '/')+1]))
	tool := r.Tool
	if tool == nil {
		tool = func(ctx context.Context, argv ...string) error {
			out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s: %w: %s", argv[0], err, strings.TrimSpace(string(out)))
			}
			return nil
		}
	}
	if err := tool(r.ctx, ditto, "--hfsCompression", filepath.Join(folder, tmp), filepath.Join(folder, packed)); err != nil {
		return packed, nil, err
	}
	a, err := hashAt(r.ctx, vol.Node{Dir: dir, Leaf: tmp}, nil)
	if err != nil {
		return packed, nil, err
	}
	b, err := hashAt(r.ctx, vol.Node{Dir: dir, Leaf: packed}, nil)
	if err != nil {
		return packed, nil, err
	}
	if a == "" || a != b {
		return packed, nil, errors.New("its compressed copy reads other bytes")
	}
	return packed, []string{}, nil
}

// link makes one symbolic link: a new link renamed over what is there, never followed; a folder there is refused.
func (r *run) link(l Link) (entry LinkRecord, err error) {
	v, err := r.volume(l.Volume, l.Path)
	if err != nil {
		return entry, err
	}
	fail := func(err error) (LinkRecord, error) { return LinkRecord{}, fmt.Errorf("%s: %w", l.Path, err) }
	dir, err := r.folders(l.Volume, v, l.Path, false, false)
	if err != nil {
		return entry, err
	}
	defer dir.Close()
	leaf := l.Path[strings.LastIndexByte(l.Path, '/')+1:]
	target := vol.Node{Dir: dir, Leaf: leaf}
	kind, err := target.Kind()
	if err != nil {
		return fail(err)
	}
	if kind == unix.S_IFDIR {
		return fail(errors.New("a folder is there: a link is never put in its place"))
	}
	if r.step.strictLinks {
		if kind != 0 && kind != unix.S_IFLNK {
			return fail(errors.New("is a file or folder where the manifest puts a link: not replacing it"))
		}
		if kind == unix.S_IFLNK {
			buf := make([]byte, 1024)
			if n, err := unix.Readlinkat(int(dir.Fd()), leaf, buf); err == nil && string(buf[:n]) == l.Target {
				return LinkRecord{Path: l.Path, Volume: l.Volume, Target: l.Target, NotSet: []string{}}, nil
			}
		}
	}
	uid, gid, err := r.attr.ids(l.Owner)
	if err != nil {
		return fail(err)
	}
	tmp, err := tempName(".hao-link-", leaf)
	if err != nil {
		return fail(err)
	}
	if err := unix.Symlinkat(l.Target, int(dir.Fd()), tmp); err != nil {
		return fail(err)
	}
	renamed := false
	defer func() {
		if !renamed {
			unix.Unlinkat(int(dir.Fd()), tmp, 0)
		}
	}()
	made := vol.Node{Dir: dir, Leaf: tmp}
	entry = LinkRecord{Path: l.Path, Volume: l.Volume, Target: l.Target, NotSet: []string{}}
	if r.attr.Privileged {
		if err := r.attr.Set.Chown(Place{l.Volume, l.Path}, made, uid, gid); err != nil {
			return fail(fmt.Errorf("its owner could not be set: %w", err))
		}
	} else if st, err := made.Lstat(); err != nil || int(st.Uid) != uid || int(st.Gid) != gid {
		if err != nil {
			return fail(err)
		}
		entry.NotSet = append(entry.NotSet, "uid", "gid")
	}
	if l.Mode != "" {
		want, err := r.attr.wanted(l.Meta, 0o755)
		if err != nil {
			return fail(err)
		}
		if err := made.Chmod(want.mode); err != nil {
			return fail(fmt.Errorf("its mode could not be set: %w", err))
		}
	}
	if l.Mtime != nil {
		if err := setMtime(made, *l.Mtime); err != nil {
			return fail(fmt.Errorf("its date could not be set: %w", err))
		}
	}
	if r.fault != nil {
		if err := r.fault("rename", l.Path); err != nil {
			return fail(err)
		}
	}
	if kind != 0 {
		if err := r.attr.clearFlags(Place{l.Volume, l.Path}, target); err != nil {
			return fail(err)
		}
	}
	if err := unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), leaf); err != nil {
		return fail(err)
	}
	renamed = true
	buf := make([]byte, 1024)
	n, err := unix.Readlinkat(int(dir.Fd()), leaf, buf)
	if err != nil || string(buf[:n]) != l.Target {
		return fail(fmt.Errorf("the link does not point at %s", l.Target))
	}
	if r.fault != nil {
		if err := r.fault("made", l.Path); err != nil {
			return fail(err)
		}
	}
	return entry, nil
}
