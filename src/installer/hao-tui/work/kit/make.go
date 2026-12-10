package kit

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/efi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kdk"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe"
	"golang.org/x/sys/unix"
)

// Config describes a signed assembly and the local tree of checked input rows.
// The destination's parent must exist. The destination is published once.
type Config struct {
	Top, Assembly, Out string
	Rows               *place.Tree
	InPlace            string            // the checked userspace row already on the installer drive
	Digests            map[string]string // release recipe digests, for MANIFEST.txt
	Edits              recipe.Edits
}
type assembly struct {
	Schema                       int
	Target, Name, OCLP, OpenCore string
	Golden                       string `json:"golden_build"`
	Donor                        string `json:"donor_build"`
	Set                          string `json:"patch_set"`
	Size                         int64  `json:"size_bytes"`
	Inputs                       map[string]string
	Skip                         []string `json:"skip_optional"`
	CacheHook                    string   `json:"cache_rebuild_hook"`
}
type target struct {
	Model    string
	Composed bool
	EFI      map[string]any `json:"efi_build"`
}
type maker struct {
	Config
	ctx                              context.Context
	rep                              *work.Report
	temp, share, targetPath, setPath string
	a                                assembly
	target                           target
	tree                             *recipe.Tree
	plan                             *recipe.Plan
	builds                           map[string]string
	checked                          map[string]string
	kdk, revision, psp               string
}

func read(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0644)
}
func plain(s string) bool { return s != "" && filepath.Base(s) == s && s != "." && s != ".." }

func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
			return
		}
		if err != nil {
			err = &work.Stop{What: "The installation files could not be put together", Why: err.Error(), Left: "No finished kit was added", Do: []string{"Check the installation files and try again."}, Err: err}
		}
	}()
	if rep == nil {
		return errors.New("kit staging requires a running installer step")
	}
	m := &maker{Config: c, ctx: ctx, rep: rep, checked: map[string]string{}, builds: map[string]string{}}
	return m.publish([]phase{
		{"Planning", m.prepare},
		{"Preparing inputs", m.inputs},
		{"Staging recipes", m.steps},
		{"Making startup files", m.openCore},
		{"Making overlays", m.overlays},
		{"Writing the configuration", m.configuration},
		{"Recording checksums", func() error {
			if m.InPlace != "" {
				return RecordInstalled(ctx, rep, m.share, m.InPlace)
			}
			return Record(ctx, rep, m.share)
		}},
	})
}

type phase struct {
	name string
	run  func() error
}

// Publish only after every phase and the removal of all intermediate files.
func (m *maker) publish(stages []phase) (err error) {
	if _, err := os.Lstat(m.Out); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s already exists", m.Out)
	}
	parent := filepath.Dir(m.Out)
	if err := OthersCanChange(m.ctx, parent, true); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(parent, ".stage-kit-")
	if err != nil {
		return err
	}
	if m.rep != nil {
		m.rep.Run().Undo("removing kit staging files", func(context.Context) error { return place.RemovePrivate(dir) })
	}
	defer func() { err = errors.Join(err, place.RemovePrivate(dir)) }()
	m.share = filepath.Join(dir, "share")
	m.temp = filepath.Join(dir, "work")
	if err := os.Mkdir(m.temp, 0700); err != nil {
		return err
	}
	if m.rep != nil {
		m.rep.Phases(len(stages))
	}
	for _, stage := range stages {
		if err := context.Cause(m.ctx); err != nil {
			return err
		}
		if m.rep != nil {
			m.rep.Phase(stage.name, 0)
			if err := m.rep.Span("kit:"+stage.name, stage.run); err != nil {
				return err
			}
			continue
		}
		if err := stage.run(); err != nil {
			return err
		}
	}
	if err := place.RemovePrivate(m.temp); err != nil {
		return err
	}
	if err := context.Cause(m.ctx); err != nil {
		return err
	}
	return unix.RenamexNp(m.share, m.Out, unix.RENAME_EXCL)
}

func (m *maker) prepare() error {
	if err := read(m.Assembly, &m.a); err != nil {
		return err
	}
	a := m.a
	if a.Name == "" || a.Schema != 1 || !plain(a.Golden) || !plain(a.Donor) || !plain(a.Target) || !plain(a.Set) || a.Size <= 0 {
		return errors.New("the assembly has an unknown schema, target, patch set, build or size")
	}
	if m.Rows == nil {
		return errors.New("the input rows are missing")
	}
	tree, err := recipe.Open(m.Top)
	if err != nil {
		return err
	}
	m.tree = tree
	m.targetPath = tree.TargetPath(a.Target)
	m.setPath = tree.SetPath(a.Set)
	if err := read(m.targetPath, &m.target); err != nil {
		return err
	}
	if m.target.Composed {
		return errors.New("the composed target needs a reviewed OpenCore configuration record")
	}
	if m.target.Model == "" || m.target.EFI == nil {
		return errors.New("the target does not define its model and startup files")
	}
	sets, err := tree.HardwareSets(m.targetPath)
	if err != nil {
		return err
	}
	if (len(sets) > 0) != (a.Inputs["hardware"] != "") {
		return errors.New("the hardware input differs from the target's selected patch sets")
	}
	for _, n := range []string{"native", "extensions", "boot", "driverkit", "recovery"} {
		if !plain(a.Inputs[n]) {
			return fmt.Errorf("missing donor row for %s", n)
		}
	}
	for _, f := range []string{"assembly-source", "assembly-inputs", "hooks", "post", "kdk", "pristine"} {
		if err := os.MkdirAll(m.at(f), 0755); err != nil {
			return err
		}
	}
	locks := filepath.Join(m.Top, "pipeline", "inputs")
	slices.Sort(m.a.Skip)
	m.a.Skip = slices.Compact(m.a.Skip)
	p, err := tree.Plan(m.ctx, m.setPath, m.targetPath, a.Golden+"/"+a.Donor, recipe.PlanOptions{Locks: []string{filepath.Join(locks, "golden", a.Golden), filepath.Join(locks, a.Donor), filepath.Join(locks, "common")}, Skip: m.a.Skip, Count: m.count})
	if err != nil {
		return err
	}
	if err := os.WriteFile(m.at("optional.json"), p.Record(m.a.Skip), 0644); err != nil {
		return err
	}
	p.Steps = slices.DeleteFunc(p.Steps, func(s recipe.Step) bool { return s.Stage == "recovery" })
	if len(p.Steps) < 2 || p.Steps[0].Name != "darwin27-kernel" || p.Steps[1].Name != "golden-gate-userspace" {
		return errors.New("the set must start with darwin27-kernel and golden-gate-userspace")
	}
	post := false
	for _, s := range p.Steps {
		if !plain(s.Name) || s.Stage != "post" && (s.Stage != "oclp-hook" || post) {
			return fmt.Errorf("unexpected recipe or stage order at %s", s.Name)
		}
		post = s.Stage == "post"
		for _, r := range s.Inputs {
			if !plain(r) {
				return fmt.Errorf("invalid input row %q", r)
			}
		}
	}
	m.plan = p
	return os.WriteFile(m.at("patches.txt"), []byte(p.Text()), 0644)
}
func (m *maker) at(s ...string) string { return filepath.Join(m.share, filepath.Join(s...)) }
func (m *maker) count(n int64) {
	if m.rep != nil {
		m.rep.Add(n)
	}
}
func (m *maker) command(name string, args ...string) error {
	out, err := apple27.Command(m.ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(name), err, strings.TrimSpace(string(out)))
	}
	return nil
}
func (m *maker) copy(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return m.command("/usr/bin/ditto", src, dst)
}
func (m *maker) row(n string) (place.Row, error) {
	r, ok := m.Rows.Find(n)
	if !ok {
		return r, fmt.Errorf("no input row %s", n)
	}
	return r, nil
}
func (m *maker) take(n string) (string, error) {
	if path, ok := m.checked[n]; ok {
		return path, nil
	}
	r, err := m.row(n)
	if err != nil {
		return "", err
	}
	if !plain(n) {
		return "", fmt.Errorf("invalid input row %q", n)
	}
	parent := filepath.Join(m.temp, "rows", n)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(parent, filepath.Base(r.Path))
	if err := recipe.StageRow(m.ctx, m.Top, r, path, m.count); err != nil {
		return "", err
	}
	m.checked[n] = path
	return path, nil
}
func (m *maker) stage(n, dst string) error {
	r, err := m.row(n)
	if err != nil {
		return err
	}
	if n == "golden_gate_userspace" && m.InPlace != "" {
		if _, ok := m.checked[n]; !ok {
			real, err := filepath.EvalSymlinks(r.Path)
			if err != nil {
				return err
			}
			at, err := filepath.EvalSymlinks(m.InPlace)
			if err != nil {
				return err
			}
			if real != at {
				return errors.New("the userspace input is not the row written on the drive")
			}
			if err := r.At(at).Check(m.ctx, m.count); err != nil {
				return err
			}
			m.checked[n] = at
		}
		return os.Symlink(m.checked[n], dst)
	}
	if src, ok := m.checked[n]; ok && r.SHA256 != "-" {
		// Already staged and verified inside this run's private 0700 share folder: clone directly rather than
		// re-hashing multi-GB inputs per recipe. Record() still hashes every file in m.share before publish.
		if strings.HasPrefix(src, m.share+string(filepath.Separator)) {
			st, err := os.Lstat(src)
			if err != nil {
				return err
			}
			flag := "-pc"
			if st.IsDir() {
				flag = "-Rpc"
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			return m.command("/bin/cp", flag, src, dst)
		}
		r = r.At(src)
	}
	if err := recipe.StageRow(m.ctx, m.Top, r, dst, m.count); err != nil {
		return err
	}
	if _, ok := m.checked[n]; !ok {
		m.checked[n] = dst
	}
	return nil
}
func (m *maker) inputs() error {
	for role, n := range m.a.Inputs {
		if !slices.Contains([]string{"native", "extensions", "boot", "driverkit", "recovery", "hardware"}, role) {
			return fmt.Errorf("unknown donor %q", role)
		}
		if err := m.stage(n, m.at("assembly-inputs", role)); err != nil {
			return err
		}
	}
	if err := m.stage("fl", m.at("pristine", "fl")); err != nil {
		return err
	}
	if err := os.Chmod(m.at("pristine", "fl"), 0755); err != nil {
		return err
	}
	if _, err := m.row("volgroup"); err == nil {
		if err := m.stage("volgroup", m.at("pristine", "volgroup")); err != nil {
			return err
		}
		if err := os.Chmod(m.at("pristine", "volgroup"), 0755); err != nil {
			return err
		}
	}
	oclp, err := m.take("oclp_source")
	if err != nil {
		return err
	}
	if err := m.readOCLPMeta(oclp); err != nil {
		return err
	}
	r, err := m.row("kdk")
	if err != nil {
		return err
	}
	v := regexp.MustCompile(`^Kernel_Debug_Kit_([\d.]+)_build_(\w+)\.dmg$`).FindStringSubmatch(filepath.Base(r.Path))
	if len(v) != 3 || v[2] != m.a.Donor {
		return fmt.Errorf("unknown Kernel Debug Kit for %s", m.a.Donor)
	}
	m.kdk = "KDK_" + v[1] + "_" + v[2] + ".kdk"
	return kdk.Expand(m.ctx, m.rep, kdk.Config{Image: r.Path, Pin: apple27.Pin{SHA256: r.SHA256}, Work: m.temp, Out: m.at("kdk", m.kdk)})
}

func (m *maker) readOCLPMeta(oclp string) error {
	f, err := os.Open(oclp)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	first := true
	var constants []byte
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if first {
			first = false
			m.revision = header.PAXRecords["comment"]
			if m.a.OCLP == "" || !strings.HasPrefix(m.revision, m.a.OCLP) {
				return fmt.Errorf("the OCLP archive is for %q, expected %q", m.revision, m.a.OCLP)
			}
		}
		if strings.TrimPrefix(header.Name, "./") == "opencore_legacy_patcher/constants.py" {
			constants, err = io.ReadAll(io.LimitReader(tr, 4<<20))
			if err != nil {
				return err
			}
			break
		}
	}
	if len(constants) == 0 {
		return errors.New("the OCLP archive has no constants.py")
	}
	version := regexp.MustCompile(`patcher_support_pkg_version:\s*str\s*=\s*"([^"]+)"`).FindSubmatch(constants)
	if len(version) != 2 {
		return errors.New("the OCLP archive has no support package version")
	}
	m.psp = string(version[1])
	return nil
}
func (m *maker) openCore() error {
	record, err := m.take(efi.Row)
	if err != nil {
		return err
	}
	r, _ := m.row(efi.Row)
	base, ok := m.target.EFI["base"].(string)
	if !ok {
		base = efi.BaseOCLP
	}
	name := m.target.Model
	if base == efi.BaseTested {
		name = m.a.Target
	}
	settings, _ := m.target.EFI["settings"].(map[string]any)
	oc := m.a.OpenCore
	if oc == "" {
		oc = "release"
	}
	c := efi.Config{Record: record, RecordPin: apple27.Pin{SHA256: r.SHA256}, Base: base, Name: name, Settings: settings, Work: m.temp, Out: m.at("assembly-source", "esp"), Archives: map[string]efi.Archive{}}
	for id, n := range map[string]string{efi.OCLPSource: "oclp_source", efi.OpenCore: "opencore_" + oc, efi.VirtualSMC: "virtualsmc_release", efi.HFSPlus: "ocbinarydata_hfsplus"} {
		r, err := m.row(n)
		if err != nil {
			return err
		}
		c.Archives[id] = efi.Archive{Path: r.Path, Pin: apple27.Pin{SHA256: r.SHA256}}
	}
	var metadata struct {
		Builder struct {
			Revision string `json:"oclp_revision"`
		}
		Archives map[string]struct{ SHA256 string }
	}
	if err := read(record, &metadata); err != nil {
		return err
	}
	if metadata.Builder.Revision != m.a.OCLP || metadata.Archives[efi.OpenCore].SHA256 != c.Archives[efi.OpenCore].Pin.SHA256 {
		return errors.New("the OpenCore record names another OCLP revision or OpenCore release")
	}
	return efi.Make(m.ctx, m.rep, c)
}
