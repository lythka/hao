package tahoe

import (
	"bytes"
	"context"
	"encoding/binary"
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
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/program"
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

// cutImages runs the Python worker that cuts single libraries, which Tahoe has only inside its shared cache, out of it and
// signs them. It is hao's donor tool with a recipe that names nothing else.
func (m *maker) cutImages(ctx context.Context) error {
	recipe, err := pyJSON(map[string]any{"origin": map[string]any{}, "system_roots": []string{}, "build_tools": []string{},
		"required_image_roles": []string{}, "cache_images": m.recipe.CacheImages})
	if err != nil {
		return err
	}
	file, none := m.path("cut.json"), m.path("none")
	if err := errors.Join(os.WriteFile(file, recipe, 0o644), os.WriteFile(none, nil, 0o644)); err != nil {
		return err
	}
	return program.Run(ctx, m.rep, program.Command{Dir: m.Top, Grace: time.Second, Argv: []string{m.Python, "-I",
		filepath.Join(m.Top, "src/host-tools/tahoe-donors/make"), "native", "--recipe", file, "--output", m.path("cut"), "--tree", m.path("tree"),
		"--metadata", none, "--links", none, "--cache", m.path("os-cache")}})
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
