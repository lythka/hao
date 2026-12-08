package tahoe

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/dsc"
)

// baseSystem makes Tahoe's BaseSystem image from Apple's PATCH, which replaces all of it.
func (m *maker) baseSystem(ctx context.Context, patch string, weight int64) error {
	head := make([]byte, 24)
	f, err := os.Open(patch)
	if err != nil {
		return err
	}
	_, err = io.ReadFull(f, head)
	f.Close()
	if err != nil || !bytes.HasPrefix(head, []byte("BXDIFF50")) || binary.LittleEndian.Uint64(head[8:]) != 0 {
		return errors.Join(err, errors.New("Apple's BaseSystem is not packed the way hao knows"))
	}
	dir := m.path("basesystem.out")
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	out := filepath.Join(dir, filepath.Base(patch))
	// the tool wants a file to patch; one that is replaced whole is not read
	if err := m.watch(m.tool.Command(ctx, "ota", "patch", "bxdiff", "--single", patch, patch, "--output", dir), out,
		int64(binary.LittleEndian.Uint64(head[16:])), weight); err != nil {
		return err
	}
	m.rep.Log(work.Info, "BaseSystem is made")
	return errors.Join(os.Remove(patch), os.Rename(out, m.path(m.baseSystemFile())))
}

// baseSystemFile is where the layout names the image.
func (m *maker) baseSystemFile() string { return "out/BaseSystem-" + m.recipe.Arch + ".dmg" }

// caches are the shared caches taken out of the cryptexes.
type caches struct {
	driverKit map[string]fs.FileInfo // by name, as they are in the cryptex: with their owner and flags
	os        map[string]bool        // families
	cut       bool
}

// cryptex makes a system cryptex from Apple's PATCH and takes the shared caches out of it that are still missing when the
// cryptexes before it are done. It closes DONE when it is.
func (m *maker) cryptex(ctx context.Context, later *errgroup.Group, patch string, weight int64, before <-chan struct{}, done chan<- struct{}) error {
	image := patch + ".dmg" // where the tool puts it
	if err := m.watch(m.tool.Command(ctx, "ota", "patch", "rsr", "--cryptex", patch), image, 0, weight); err != nil {
		return err
	}
	m.rep.Log(work.Info, filepath.Base(patch)+" is made")
	if err := os.Remove(patch); err != nil {
		return err
	}
	select {
	case <-before:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	if err := m.mounted(ctx, image, func(root *os.Root) error { return m.takeCaches(ctx, root) }); err != nil {
		return err
	}
	if !m.caches.cut && m.caches.hasAll(m.recipe.OSCache.Families) {
		m.caches.cut = true
		later.Go(func() error { return m.cutImages(ctx) })
	}
	close(done)
	m.rep.Log(work.Info, filepath.Base(patch)+": the shared caches are copied")
	return os.Remove(image)
}

var (
	driverKitPart = regexp.MustCompile(`\.(atlas|symbols|\d+)$`)
	osCachePart   = regexp.MustCompile(`\.(atlas|symbols|map|\d+)$`)
)

func (m *maker) takeCaches(ctx context.Context, root *os.Root) error {
	c, dk := &m.caches, m.recipe.DriverKit
	if c.os == nil {
		c.driverKit, c.os = map[string]fs.FileInfo{}, map[string]bool{}
	}
	copyOut := func(from, to string) (fs.FileInfo, error) {
		f, err := root.Open(from)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		return st, writeFile(ctx, to, f)
	}
	list := func(dir string) ([]string, error) { return fs.Glob(root.FS(), dir+"/dyld_shared_cache_*") }
	names, err := list(dk.Path)
	if err != nil {
		return err
	}
	for _, p := range names {
		name := path.Base(p)
		if c.driverKit[name] != nil || !slices.Contains(slices.Concat(dk.Required, dk.Optional), driverKitPart.ReplaceAllString(name, "")) {
			continue
		}
		if c.driverKit[name], err = copyOut(p, m.path("driverkit", name)); err != nil {
			return err
		}
	}
	if names, err = list(m.recipe.OSCache.Path); err != nil {
		return err
	}
	had := maps.Clone(c.os) // a family comes whole from one cryptex: its main file names the others by their UUIDs
	for _, p := range names {
		name := path.Base(p)
		family := osCachePart.ReplaceAllString(name, "")
		if had[family] || !slices.Contains(m.recipe.OSCache.Families, family) {
			continue
		}
		if _, err := copyOut(p, m.path("os-cache", name)); err != nil {
			return err
		}
		c.os[family] = true
	}
	if len(c.os) > 0 && len(had) == 0 {
		if _, err := copyOut(versionFile, m.path("os-cache", path.Base(versionFile))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (c *caches) hasAll(families []string) bool {
	return !slices.ContainsFunc(families, func(f string) bool { return !c.os[f] })
}

// complete refuses caches that are not all there, or whose owner was not read from the cryptex.
func (c *caches) complete(r *recipe) error {
	var lacks []string
	for _, f := range r.DriverKit.Required {
		if c.driverKit[f] == nil {
			lacks = append(lacks, "the DriverKit cache "+f)
		}
	}
	for _, f := range r.OSCache.Families {
		if !c.os[f] {
			lacks = append(lacks, "the system cache "+f)
		}
	}
	if lacks != nil {
		return missing(lacks)
	}
	for name, st := range c.driverKit {
		if uid := st.Sys().(*syscall.Stat_t).Uid; r.DriverKit.OwnerUID != nil && uid != *r.DriverKit.OwnerUID {
			return fmt.Errorf("the DriverKit cache %s belongs to user %d, not %d", name, uid, *r.DriverKit.OwnerUID)
		}
	}
	return nil
}

// cutImage is a library Tahoe has only inside its shared cache, made a file at its own path.
type cutImage struct {
	Path     string `json:"path"`   // in the system, which stays its install name
	Family   string `json:"family"` // the cache's main file
	Metadata *struct {
		UID   uint64 `json:"uid"`
		GID   uint64 `json:"gid"`
		Mode  string `json:"mode"`
		Flags string `json:"flags"`
	} `json:"metadata"` // what the installed file gets: it has no entry in Apple's list
}

// madeCut is a library that was cut, with its records.
type madeCut struct {
	cutImage
	file    string // signed
	main    string // the cache's main file's sha256
	report  *dsc.Report
	checked *dsc.Checked
}

// form: the row tahoe_native_donors pins CoreWiFi as the Python tool's third revision cut it (dsc.Form). With dsc.Right
// the library is another file, which loads and works the same; the row's checksum has to change with it.
const form = dsc.AsRevision3

// verifiedCuts holds, in the hao tree, the records of cut libraries that were checked with Apple's developer tools when
// their rows were pinned, by the sha256 of the signed file.
const verifiedCuts = "src/host-tools/tahoe-donors/cache-dylib-verified.json"

func cutOut(ctx context.Context, dir, arch, image string) ([]byte, *dsc.Report, error) {
	c, err := dsc.Open(dir, arch)
	if err != nil {
		return nil, nil, err
	}
	defer c.Close()
	return c.Cut(ctx, image, dsc.Options{Form: form})
}

// cutImages cuts the libraries the recipe names out of the shared cache, signs them and checks them.
func (m *maker) cutImages(ctx context.Context) error {
	cut, sign, check := m.cutter, m.sign, m.checkCut
	if cut == nil {
		cut = cutOut
	}
	if sign == nil {
		sign = dsc.Sign
	}
	if check == nil {
		check = dsc.Check
	}
	var table struct {
		Images map[string]struct {
			Verification *dsc.Checked `json:"verification"`
		} `json:"images"`
	}
	if b, err := os.ReadFile(filepath.Join(m.Top, verifiedCuts)); err == nil {
		if err := json.Unmarshal(b, &table); err != nil {
			return fmt.Errorf("%s: %w", verifiedCuts, err)
		}
	}
	for _, item := range m.recipe.CacheImages {
		name := path.Base(item.Path)
		main := m.path("os-cache", item.Family)
		if st, err := os.Stat(main); err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("the shared cache %s that holds %s is missing", item.Family, name)
		}
		made := madeCut{cutImage: item, file: m.path("cut", item.Path)}
		var err error
		if made.main, err = hashFile(ctx, main, func(int64) {}); err != nil {
			return err
		}
		var data []byte
		if data, made.report, err = cut(ctx, m.path("os-cache"), strings.TrimPrefix(item.Family, "dyld_shared_cache_"), "/"+item.Path); err != nil {
			return fmt.Errorf("%s could not be cut out of Tahoe's shared cache: %w", name, err)
		}
		// codesign names the signature after the file: it is signed under its own name
		if err := errors.Join(os.MkdirAll(filepath.Dir(made.file), 0o755), os.WriteFile(made.file, data, 0o755), os.Chmod(made.file, 0o755)); err != nil {
			return err
		}
		if err := sign(ctx, made.file); err != nil {
			return fmt.Errorf("signing %s: %w", name, err)
		}
		sum, err := hashFile(ctx, made.file, func(int64) {})
		if err != nil {
			return err
		}
		// Bytes that were checked when the row was pinned have their record in the hao tree: the check needs Apple's
		// developer tools, which a person's Mac does not have. Any other library is checked here.
		if e, ok := table.Images[sum]; ok && e.Verification != nil {
			made.checked = e.Verification
		} else if made.checked, err = check(ctx, made.file, made.report); err != nil {
			return fmt.Errorf("%s could not be checked: %w", name, err)
		}
		if len(made.checked.Errors) > 0 {
			return fmt.Errorf("%s, cut out of Tahoe's shared cache, is not right:\n%s", name, strings.Join(made.checked.Errors, "\n"))
		}
		m.cuts = append(m.cuts, made)
		m.rep.Log(work.Info, name+" is cut out of the shared cache")
	}
	return nil
}

// tick is how often a program's output file is measured.
const tick = 200 * time.Millisecond

// watch runs CMD and counts its progress by its output file OUT: how much of SIZE is written, as a share of WEIGHT bytes of
// the step. SIZE 0: what the program has reserved for the file on the disk.
func (m *maker) watch(cmd *exec.Cmd, out string, size, weight int64) error {
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	t := time.NewTicker(tick)
	defer t.Stop()
	var counted int64
	for {
		select {
		case err := <-ended:
			if err != nil {
				return fmt.Errorf("%s: %w: %s", filepath.Base(cmd.Path), err, bytes.TrimSpace(said.Bytes()))
			}
			if _, err := os.Stat(out); err != nil {
				return fmt.Errorf("%s made nothing: %w", filepath.Base(cmd.Path), err)
			}
			m.rep.Add(weight - counted)
			return nil
		case <-t.C:
			st, err := os.Stat(out)
			if err != nil {
				continue
			}
			whole := size
			if whole == 0 {
				whole = st.Sys().(*syscall.Stat_t).Blocks * 512
			}
			if whole <= 0 {
				continue
			}
			if now := int64(float64(weight) * min(1, float64(st.Size())/float64(whole))); now > counted {
				m.rep.Add(now - counted)
				counted = now
			}
		}
	}
}
