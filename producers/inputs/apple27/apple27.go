// Package apple27 makes the installer's macOS 27 parts from Apple's whole restore image (IPSW) on this Mac: the System,
// OS, App and Rosetta images, BaseSystem, the installer's artwork and the Darwin 27 kernel. Each part is one step, is
// hashed while it is written, and takes its final name only when its sha256 is the pinned one.
package apple27

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"howett.net/plist"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/diskio"
	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/work"
)

// Board is the Mac whose restore identity names the images: every Apple silicon Mac's identity names the same ones.
const Board = "j293ap"

const (
	variant   = "Customer Erase Install (IPSW)"
	manifest  = "BuildManifest.plist"
	identityF = "identity.plist"
	recordF   = "userspace.json"
)

// role is one image of the userspace part: its file, without .dmg, and its component in the build manifest.
type role struct{ name, key string }

var (
	userspace  = []role{{"filesystem", "OS"}, {"os", "Cryptex1,SystemOS"}, {"app", "Cryptex1,AppOS"}, {"rosetta", "Cryptex1,RosettaOS"}}
	baseSystem = role{"basesystem", "BaseSystem"}
)

// Pin is what a file or part must be. Size is for the progress only when the part is made here; 0 is not known.
type Pin = artifact.Pin

// Config is what the parts are made from.
type Config struct {
	IPSW    string // Apple's restore image, a whole local file
	IPSWPin Pin
	Tool    string // the ipsw tool's release archive (input row ipsw_tool)
	ToolPin Pin
	Work    string           // a folder of this user's for the tool and the mount points; nothing large is written there
	Commit  string           // hao's commit, for the images' own record
	Mount   diskio.MountFunc // read-only image mounter (nil uses defaultMount wired to disk/dmg)
	runs    runner           // a test gives its own programs
	pause   time.Duration    // before Apple's key server is asked again; a test does not wait
}

// Maker makes the parts of one release. Its methods may run side by side.
type Maker struct {
	c  Config
	mu sync.Mutex
	// opened by the first step that needs them
	src  *source
	tool *tool
}

// New is a Maker. Close it when no step runs any more.
func New(c Config) *Maker {
	if c.runs == (runner{}) {
		c.runs, c.pause = system, time.Second
	}
	return &Maker{c: c}
}

func (m *Maker) mounted(ctx context.Context, rep *work.Report, image string, fn func(*os.Root) error, options ...string) error {
	if m.c.Mount != nil {
		return m.c.Mount(ctx, rep, m.c.Work, image, fn, options...)
	}
	return Mounted(ctx, rep, m.c.Work, image, fn, options...)
}

// Close closes the restore image and removes the unpacked tool.
func (m *Maker) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	if m.src != nil {
		errs = append(errs, m.src.f.Close())
		m.src = nil
	}
	if m.tool != nil {
		errs = append(errs, os.RemoveAll(m.tool.dir))
		m.tool = nil
	}
	return errors.Join(errs...)
}

// source is the open restore image. Everything is read from the one file that was checked.
type source struct {
	f        *os.File
	zip      *zip.Reader
	identity map[string]any
	build    string
	version  string
}

// open opens and checks the restore image and unpacks the tool, once. The check is the step's first phase.
func (m *Maker) open(ctx context.Context, rep *work.Report) (*source, *tool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.src == nil {
		if rep != nil {
			rep.Phases(2)
		}
		s, err := openSource(ctx, rep, m.c.IPSW, m.c.IPSWPin)
		if err != nil {
			return nil, nil, err
		}
		m.src = s
	}
	if m.tool == nil {
		t, err := openTool(ctx, m.c)
		if err != nil {
			return nil, nil, err
		}
		m.tool = t
	}
	return m.src, m.tool, nil
}

func openSource(ctx context.Context, rep *work.Report, path string, pin Pin) (_ *source, err error) {
	bad := func(why string, err error) error {
		return &work.Stop{What: "Apple's macOS 27 file cannot be used", Why: why, Left: "nothing was made from it",
			Do: []string{"Start again: hao downloads the file again when it is not the right one."}, Err: err}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, bad("it could not be opened", err)
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, bad("it could not be read", err)
	}
	if !st.Mode().IsRegular() || pin.Size > 0 && st.Size() != pin.Size {
		return nil, bad("it is not whole", fmt.Errorf("%s: %d bytes, want %d", path, st.Size(), pin.Size))
	}
	var add func(int64)
	if rep != nil {
		rep.Phase("checking", st.Size())
		rep.Item(filepath.Base(path))
		add = rep.Add
	}
	got, _, err := work.Hash(ctx, f, add)
	if err != nil {
		return nil, stopped(ctx, bad("it could not be read", err))
	}
	if got != pin.SHA256 {
		return nil, bad("it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", path, got, pin.SHA256))
	}
	z, err := zip.NewReader(f, st.Size())
	if err != nil {
		return nil, bad("its contents could not be read", err)
	}
	s := &source{f: f, zip: z}
	if err := s.choose(); err != nil {
		return nil, bad("its contents are not what hao knows", err)
	}
	return s, nil
}

// choose reads the build manifest and takes the one identity that erases and installs Board.
func (s *source) choose() error {
	r, err := s.zip.Open(manifest)
	if err != nil {
		return err
	}
	defer r.Close()
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var m struct {
		Identities []map[string]any `plist:"BuildIdentities"`
		Build      string           `plist:"ProductBuildVersion"`
		Version    string           `plist:"ProductVersion"`
	}
	if _, err := plist.Unmarshal(raw, &m); err != nil {
		return err
	}
	var found []map[string]any
	for _, id := range m.Identities {
		if info, _ := id["Info"].(map[string]any); info["DeviceClass"] == Board && info["Variant"] == variant {
			found = append(found, id)
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("%s: expected one erase identity, found %d", Board, len(found))
	}
	s.identity, s.build, s.version = found[0], m.Build, m.Version
	return nil
}

// member is the image of component KEY in the restore image.
func (s *source) member(key string) (*zip.File, error) {
	comp, _ := s.identity["Manifest"].(map[string]any)
	one, _ := comp[key].(map[string]any)
	info, _ := one["Info"].(map[string]any)
	name, _ := info["Path"].(string)
	for _, f := range s.zip.File {
		if name != "" && f.Name == name {
			return f, nil
		}
	}
	return nil, fmt.Errorf("the restore image has no %s (%q)", key, name)
}

// image is one image to write: where it comes from and, for an encrypted one, its key.
type image struct {
	role
	from *zip.File
	key  string
}

// plan finds the images of ROLES and asks for their keys. It runs before anything is written, so a Mac without the
// internet stops here and not after the first 14 GB.
func (s *source) plan(ctx context.Context, rep *work.Report, t *tool, roles ...role) ([]image, error) {
	var out []image
	for _, r := range roles {
		f, err := s.member(r.key)
		if err != nil {
			return nil, failed("a macOS 27 image could not be found", err)
		}
		im := image{role: r, from: f}
		if strings.HasSuffix(f.Name, ".aea") {
			if im.key, err = t.key(ctx, rep, f); err != nil {
				return nil, err
			}
		}
		out = append(out, im)
	}
	return out, nil
}

// write writes IM to P. An encrypted image goes from the restore image straight through aea: no copy is made of it.
func (im image) write(ctx context.Context, rep *work.Report, t *tool, p *part) error {
	r, err := im.from.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	if rep != nil {
		rep.Item(p.name())
	}
	if im.key == "" {
		return p.fill(ctx, r, rep)
	}
	return t.decrypt(ctx, im.key, r, func(out io.Reader) error { return p.fill(ctx, out, rep) })
}

// Userspace writes the System, OS, App and Rosetta images and identity.plist into DIR (made when it is not there), which
// on a real run is their final place on the USB drive. PIN is the row golden_gate_userspace: the images have no pins of
// their own, so all keep their unfinished names until together they are the row. An earlier run's images are kept.
func (m *Maker) Userspace(ctx context.Context, rep *work.Report, dir string, pin Pin) (err error) {
	if err := Known(dir); err != nil {
		return err
	}
	if ok, err := KeepUserspace(ctx, rep, dir, pin); ok || err != nil {
		return err
	}
	s, t, err := m.open(ctx, rep)
	if err != nil {
		return err
	}
	images, err := s.plan(ctx, rep, t, userspace...)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return failed("the folder for the macOS 27 images could not be made", err)
	}
	if rep != nil {
		rep.Phase("writing", pin.Size)
	}
	var parts []*part
	defer func() {
		for _, p := range parts {
			p.drop()
		}
	}()
	names := map[string]string{}
	rec := record{Unit: "src/installer/hao-tui/work/apple27", Revision: 1, Commit: m.c.Commit, Build: s.build, Version: s.version,
		IPSW: m.c.IPSWPin.SHA256, Board: Board, Components: map[string]component{}}
	add := func(name string, fill func(*part) error) error {
		p, err := newPart(filepath.Join(dir, name))
		if err != nil {
			return failed(name+" could not be written", err)
		}
		parts = append(parts, p)
		if err = fill(p); err == nil {
			err = p.finish()
		}
		if err != nil {
			return stopped(ctx, failed(name+" could not be written", err))
		}
		names[name] = p.sum()
		return nil
	}
	id, err := coreplist.WritePlist(s.identity, false)
	if err != nil {
		return failed("the list of macOS 27's parts could not be written", err)
	}
	if err := add(identityF, func(p *part) error { return p.fill(ctx, strings.NewReader(string(id)), rep) }); err != nil {
		return err
	}
	for _, im := range images {
		if err := add(im.name+".dmg", func(p *part) error { return im.write(ctx, rep, t, p) }); err != nil {
			return err
		}
		p := parts[len(parts)-1]
		rec.Components[im.name] = component{im.from.Name, p.sum(), p.n}
	}
	if got := treeSum(names); got != pin.SHA256 {
		return wrong("the macOS 27 images", got, pin)
	}
	// The record is outside the row's sha256: the installed system keeps it, to say what it was made from.
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := add(recordF, func(p *part) error { return p.fill(ctx, strings.NewReader(string(b)+"\n"), nil) }); err != nil {
		return err
	}
	for _, p := range parts {
		if err := p.place(); err != nil {
			return failed("the macOS 27 images could not be put in place", err)
		}
	}
	if rep != nil {
		rep.Note(fmt.Sprintf("%d images, checked", len(images)))
	}
	return nil
}

type component struct {
	Member string `json:"member"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// record is userspace.json.
type record struct {
	Unit       string               `json:"unit"`
	Revision   int                  `json:"revision"`
	Commit     string               `json:"commit"`
	Build      string               `json:"build"`
	Version    string               `json:"version"`
	IPSW       string               `json:"ipsw_sha256"`
	Board      string               `json:"board"`
	Components map[string]component `json:"components"`
}

// rowFiles are the files the row's sha256 covers.
func rowFiles() []string {
	out := []string{identityF}
	for _, r := range userspace {
		out = append(out, r.name+".dmg")
	}
	return out
}

// Known refuses a folder that holds anything but this part's files: it would not be the row, and it is not ours to delete.
func Known(dir string) error {
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return failed("the folder for the macOS 27 images could not be read", err)
	}
	for _, e := range es {
		name := strings.TrimSuffix(e.Name(), unfinished)
		if !e.Type().IsRegular() || name != recordF && !slices.Contains(rowFiles(), name) {
			return &work.Stop{What: "the folder for the macOS 27 images holds something else", Why: filepath.Join(dir, e.Name()),
				Left: "nothing was written", Do: []string{"Move it away and start again."}}
		}
	}
	return nil
}

// KeepUserspace reports images of an earlier run that are the row.
func KeepUserspace(ctx context.Context, rep *work.Report, dir string, pin Pin) (bool, error) {
	var total int64
	for _, name := range append(rowFiles(), recordF) {
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !st.Mode().IsRegular() || name != recordF && st.Mode().Perm() != 0o644 {
			return false, nil
		}
		total += st.Size()
	}
	var add func(int64)
	if rep != nil {
		rep.Phase("checking", total)
		add = rep.Add
	}
	names := map[string]string{}
	for _, name := range rowFiles() {
		if rep != nil {
			rep.Item(name)
		}
		got, err := work.HashFile(ctx, nil, filepath.Join(dir, name), add)
		if err != nil {
			return false, stopped(ctx, failed(name+" could not be read", err))
		}
		names[name] = got
	}
	if treeSum(names) != pin.SHA256 {
		return false, nil
	}
	if rep != nil {
		rep.Keep()
	}
	return true, nil
}

// BaseSystem writes macOS 27's BaseSystem image to OUT. PIN is the row golden_gate_basesystem.
func (m *Maker) BaseSystem(ctx context.Context, rep *work.Report, out string, pin Pin) error {
	if ok, err := Keep(ctx, rep, out, pin); ok || err != nil {
		return err
	}
	s, t, err := m.open(ctx, rep)
	if err != nil {
		return err
	}
	images, err := s.plan(ctx, rep, t, baseSystem)
	if err != nil {
		return err
	}
	if rep != nil {
		rep.Phase("writing", pin.Size)
	}
	return one(ctx, "macOS 27's BaseSystem", out, pin, func(p *part) error { return images[0].write(ctx, rep, t, p) })
}

// InstallerArtFromRoot writes the installer artwork tar from a read-only mounted BaseSystem root to OUT.
func InstallerArtFromRoot(ctx context.Context, rep *work.Report, root *os.Root, out string, pin Pin) error {
	files, err := artFiles(root)
	if err != nil {
		return failed("the installer's artwork was not found", err)
	}
	var total int64
	for _, f := range files {
		total += f.size
	}
	if rep != nil {
		rep.Phase("reading", total)
	}
	return one(ctx, "the installer's artwork", out, pin, func(p *part) error { return writeTar(ctx, rep, root, files, p) })
}

// InstallerArt writes the look of Apple's installer, its icon and its licence in every language, to OUT as a tar, from the
// BaseSystem image BASE. PIN is the row golden_gate_installer_art.
func (m *Maker) InstallerArt(ctx context.Context, rep *work.Report, base, out string, pin Pin) error {
	if ok, err := Keep(ctx, rep, out, pin); ok || err != nil {
		return err
	}
	return m.mounted(ctx, rep, base, func(root *os.Root) error {
		return InstallerArtFromRoot(ctx, rep, root, out, pin)
	})
}

// KernelFromRoot copies the Darwin 27 Intel kernel from a read-only mounted System root to OUT.
func KernelFromRoot(ctx context.Context, rep *work.Report, root *os.Root, out string, pin Pin) error {
	f, err := root.Open("System/Library/Kernels/kernel")
	if err != nil {
		return failed("the Darwin 27 kernel was not found", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil {
		err = intelKernel(f)
	}
	if err != nil {
		return failed("the Darwin 27 kernel cannot be used", err)
	}
	if rep != nil {
		rep.Phase("copying", st.Size())
	}
	return one(ctx, "the Darwin 27 kernel", out, pin, func(p *part) error {
		return p.fill(ctx, io.NewSectionReader(f, 0, st.Size()), rep)
	})
}

// Kernel copies the Darwin 27 kernel out of the System image to OUT. PIN is the row darwin27_kernel.
func (m *Maker) Kernel(ctx context.Context, rep *work.Report, systemImage, out string, pin Pin) error {
	if ok, err := Keep(ctx, rep, out, pin); ok || err != nil {
		return err
	}
	return m.mounted(ctx, rep, systemImage, func(root *os.Root) error {
		return KernelFromRoot(ctx, rep, root, out, pin)
	})
}

// one writes the single file OUT through FILL and gives it its name when it is PIN.
func one(ctx context.Context, what, out string, pin Pin, fill func(*part) error) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return failed(what+" could not be written", err)
	}
	p, err := newPart(out)
	if err != nil {
		return failed(what+" could not be written", err)
	}
	defer p.drop()
	if err = fill(p); err == nil {
		err = p.finish()
	}
	if err != nil {
		return stopped(ctx, failed(what+" could not be written", err))
	}
	if p.sum() != pin.SHA256 {
		return wrong(what, p.sum(), pin)
	}
	if err := p.place(); err != nil {
		return failed(what+" could not be put in place", err)
	}
	return nil
}

// Keep reports an earlier run's OUT that is PIN.
func Keep(ctx context.Context, rep *work.Report, out string, pin Pin) (bool, error) {
	st, err := os.Lstat(out)
	if err != nil || !st.Mode().IsRegular() {
		return false, nil
	}
	var add func(int64)
	if rep != nil {
		rep.Phase("checking", st.Size())
		add = rep.Add
	}
	got, err := work.HashFile(ctx, nil, out, add)
	if err != nil {
		return false, stopped(ctx, failed(filepath.Base(out)+" could not be read", err))
	}
	if got != pin.SHA256 {
		return false, nil
	}
	if rep != nil {
		rep.Keep()
	}
	return true, nil
}
