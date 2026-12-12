package tahoe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
	"howett.net/plist"

	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
)

// The donor folders: what is taken from Tahoe for one purpose, as files under payload/ROLE and a manifest with everything
// an unprivileged copy cannot carry. The rows' checksums cover the manifest, so it is written as the Python tool
// (release/host-tools/tahoe-donors) writes it. `hao install` and the image builder read it.

// record is one entry of a manifest. The fields are in the order of their names.
type record struct {
	Extraction  string            `json:"extraction,omitempty"`
	Flags       string            `json:"flags"`
	GID         uint64            `json:"gid"`
	Master      string            `json:"hardlink_metadata_from,omitempty"`
	Kind        string            `json:"kind"`
	LinkTarget  string            `json:"link_target,omitempty"`
	MappedFrom  string            `json:"mapped_source,omitempty"`
	MetaFrom    string            `json:"metadata_source"`
	Mode        string            `json:"mode"`
	MtimeNS     *int64            `json:"mtime_ns"` // always null: a file gets the time it is installed
	MapPath     string            `json:"original_map_path,omitempty"`
	Path        string            `json:"path"`
	Role        string            `json:"role"`
	SHA256      string            `json:"sha256,omitempty"`
	Size        int64             `json:"size"`
	Source      string            `json:"source"`
	Transformed string            `json:"transformation,omitempty"`
	UID         uint64            `json:"uid"`
	Xattrs      map[string]string `json:"xattrs"`
}

type total struct {
	Directories int   `json:"directories"`
	Files       int   `json:"files"`
	Bytes       int64 `json:"regular_bytes"`
	Symlinks    int   `json:"symlinks"`
}

// origin is the Tahoe installer a donor folder comes from.
type origin struct {
	Build       string `json:"build"`
	Declaration string `json:"declaration"`
	Installer   string `json:"installer_sha256"`
	Version     string `json:"version"`
}

type manifest struct {
	Entries   []*record         `json:"entries"`
	Operation string            `json:"operation"`
	Origin    origin            `json:"origin"`
	Policy    string            `json:"replacement_policy"`
	DriverKit []string          `json:"required_driverkit_families,omitempty"`
	Roles     []string          `json:"required_image_roles"`
	Schema    int               `json:"schema"`
	Totals    map[string]*total `json:"totals"`
}

// donor is a donor folder being made. Its files are all named first, then cloned and hashed side by side.
type donor struct {
	operation string
	dir       string
	records   []*record
	jobs      []job
}

// job is a file to clone to DST with MODE, and to hash into its record.
type job struct {
	src, dst string
	mode     uint32
	rec      *record
}

func (d *donor) place(r *record) string { return filepath.Join(d.dir, "payload", r.Role, r.Path) }

// add adds the file, folder or link SRC as R.
func (d *donor) add(src string, mode uint32, r *record) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if r.Xattrs == nil {
		r.Xattrs = map[string]string{}
	}
	dst := d.place(r)
	switch {
	case st.IsDir():
		r.Kind = "directory"
		err = folder(dst)
	case st.Mode()&fs.ModeSymlink != 0:
		r.Kind = "symlink"
		if r.LinkTarget, err = os.Readlink(src); err == nil {
			err = errors.Join(folder(filepath.Dir(dst)), os.Symlink(r.LinkTarget, dst))
		}
		if err == nil { // the checksum covers a link's own mode, which the umask made
			err = unix.Fchmodat(unix.AT_FDCWD, dst, 0o755, unix.AT_SYMLINK_NOFOLLOW)
		}
	case st.Mode().IsRegular():
		r.Kind, r.Size = "file", st.Size()
		d.jobs = append(d.jobs, job{src, dst, mode, r})
		err = folder(filepath.Dir(dst))
	default:
		err = fmt.Errorf("%s is not a file, folder or link", src)
	}
	d.records = append(d.records, r)
	return err
}

// folder makes DIR and the ones above it, each 0755 whatever the umask: the checksums cover it.
func folder(dir string) error {
	if _, err := os.Lstat(dir); err == nil {
		return nil
	}
	if err := folder(filepath.Dir(dir)); err != nil {
		return err
	}
	return errors.Join(os.Mkdir(dir, 0o755), os.Chmod(dir, 0o755))
}

// putTogether makes the donor folders, checks every row and puts them in place.
func (m *maker) putTogether(ctx context.Context) error {
	from, err := m.settle(ctx)
	if err != nil {
		return err
	}
	var system []string
	for _, c := range m.choices {
		if c.from == fromTahoe {
			system = append(system, c.root)
		}
	}
	donors := map[string]*donor{}
	for _, op := range []string{"native", "extensions", "driverkit", "boot", "recovery"} {
		donors[op] = &donor{operation: op, dir: m.path("rows", op)}
	}
	if err := errors.Join(
		m.addTree(ctx, donors["native"], "system", system),
		m.addTree(ctx, donors["native"], "build-tools", m.recipe.BuildTools),
		m.addTree(ctx, donors["extensions"], "extensions", m.recipe.ExtensionRoots),
		m.addDriverKit(donors["driverkit"]),
		m.addLayout(ctx, donors["boot"], donors["recovery"]),
	); err != nil {
		return err
	}
	if err := m.addCut(donors["native"]); err != nil {
		return err
	}

	// the single files: rows of their own, shared with the folders
	single := map[string]string{"tahoe_kmutil": "tree/" + m.recipe.BuildTools[0], "tahoe_basesystem": m.baseSystemFile()}
	staged := map[string]string{"tahoe_os_cache_x86_64h": m.path("os-cache")}
	for row, src := range single {
		staged[row] = m.path("rows", row)
		mode := uint32(0o644)
		if row == "tahoe_kmutil" {
			mode = 0o755
		}
		if err := clone(ctx, m.path(src), staged[row], mode); err != nil {
			return err
		}
	}
	var hashed int64
	for op, d := range donors {
		staged["tahoe_"+op+"_donors"] = d.dir
		for _, j := range d.jobs {
			hashed += j.rec.Size
		}
	}
	rows := slices.Clone(m.rows)
	for i, r := range rows {
		p := staged[r.Name()]
		if r.Name() == "tahoe_os_cache_x86_64h" { // one file stands for the folder: it names the others by their UUIDs
			p = filepath.Join(p, filepath.Base(r.Path()))
		}
		rows[i] = r.At(p)
	}
	m.rep.Phase("checking", 2*hashed)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.NumCPU())
	for _, d := range donors {
		for _, j := range d.jobs {
			g.Go(func() (err error) {
				if j.src != j.dst {
					if err := clone(gctx, j.src, j.dst, j.mode); err != nil {
						return err
					}
				}
				j.rec.SHA256, err = work.HashFile(gctx, nil, j.dst, m.rep.Add)
				return err
			})
		}
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, d := range donors {
		if err := m.write(d, from); err != nil {
			return err
		}
	}
	writeBuildRecords := func() error {
		for _, d := range donors { // who made it: outside the row's checksum
			b := append(pyjson.Dumps(map[string]any{"unit": "src/installer/hao-tui/work/tahoe", "revision": 1, "operation": d.operation, "commit": m.Commit, "origin": from}, 2, true), '\n')
			if err := os.WriteFile(filepath.Join(d.dir, "build.json"), b, 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	if m.stageDir != "" {
		if err := writeBuildRecords(); err != nil {
			return err
		}
		for _, name := range Rows {
			if err := os.Rename(staged[name], filepath.Join(m.stageDir, name)); err != nil {
				return err
			}
		}
		return nil
	}
	again, err := sizes(rows)
	if err != nil {
		return err
	}
	if m.staged != nil {
		m.staged(rows)
	}
	m.rep.Set(hashed, hashed+again)
	if err := m.check(ctx, rows); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return wrong(err)
	}
	if err := writeBuildRecords(); err != nil {
		return err
	}
	return m.placeAll(staged)
}

// settle finishes the choices with Tahoe's own files, refuses an installer that lacks something, and says which it is.
func (m *maker) settle(ctx context.Context) (o origin, err error) {
	tree := os.DirFS(m.path("tree"))
	for i := range m.choices {
		if err := m.choices[i].settle(ctx, tree); err != nil {
			return o, err
		}
	}
	m.log()
	var lacks []string
	for _, c := range m.choices {
		if _, err := os.Lstat(m.path("tree", c.root)); c.from == fromTahoe && err != nil && !slices.Contains(m.recipe.OptionalRoots, c.root) {
			lacks = append(lacks, c.root)
		}
	}
	for _, p := range m.recipe.BuildTools {
		if st, err := os.Lstat(m.path("tree", p)); err != nil || !st.Mode().IsRegular() {
			lacks = append(lacks, p)
		}
	}
	for _, p := range m.recipe.ExtensionRoots {
		if st, err := os.Lstat(m.path("tree", p)); err != nil || !st.IsDir() {
			lacks = append(lacks, p)
		}
	}
	if lacks != nil {
		return o, missing(lacks)
	}
	b, err := os.ReadFile(m.path("tree", versionFile))
	if err != nil {
		return o, err
	}
	var v struct{ ProductBuildVersion, ProductVersion string }
	if _, err := plist.Unmarshal(b, &v); err != nil {
		return o, err
	}
	if v.ProductBuildVersion == "" || m.kdk != v.ProductBuildVersion {
		return o, missing([]string{fmt.Sprintf("a Kernel Debug Kit of its own build: the installer is %s, the kit %s", v.ProductBuildVersion, m.kdk)})
	}
	// Preserve the historical declaration string because manifest.json is hashed by tahoe_*_donors pins.
	return origin{v.ProductBuildVersion, "detected from the installer by pipeline/unpack/donor-inputs", m.PackagePin.SHA256, v.ProductVersion}, nil
}

// log writes down where each folder comes from.
func (m *maker) log() {
	for _, c := range m.choices {
		from := "macOS Tahoe"
		if c.from == from27 {
			from = "macOS 27"
		}
		m.rep.Log(work.Info, fmt.Sprintf("%s: from %s (%s)", c.root, from, c.why))
	}
}

// addTree adds ROOTS of the unpacked tree, each depth first with names in order, as Apple's list describes them.
func (m *maker) addTree(ctx context.Context, d *donor, role string, roots []string) error {
	var add func(rel string) error
	add = func(rel string) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		a, ok := m.apple[rel]
		if !ok {
			return fmt.Errorf("Apple's list does not have %s", rel)
		}
		src := m.path("tree", rel)
		if err := d.add(src, a.fileMode(), &record{Role: role, Path: rel, UID: a.uid, GID: a.gid, Mode: strconv.FormatUint(a.mode, 8),
			Flags: strconv.FormatUint(a.flags, 16), Xattrs: a.xattrs, Master: a.master, MetaFrom: "installer-sys.tsv", Source: "tree/" + rel}); err != nil {
			return err
		}
		if st, err := os.Lstat(src); err != nil || !st.IsDir() {
			return err
		}
		names, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, n := range names {
			if slices.Contains(m.recipe.ExcludedNames, n.Name()) {
				continue
			}
			if err := add(path.Join(rel, n.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	for _, root := range roots {
		if _, err := os.Lstat(m.path("tree", root)); errors.Is(err, fs.ErrNotExist) && slices.Contains(m.recipe.OptionalRoots, root) {
			continue
		}
		if err := add(root); err != nil {
			return err
		}
	}
	return nil
}

func (m *maker) addDriverKit(d *donor) error {
	names, err := os.ReadDir(m.path("driverkit"))
	if err != nil {
		return err
	}
	for _, n := range names {
		st := m.caches.driverKit[n.Name()].Sys().(*syscall.Stat_t)
		mode := uint32(st.Mode) & 0o7777
		if err := d.add(m.path("driverkit", n.Name()), mode|0o200, &record{Role: "driverkit-cache", Path: n.Name(), UID: uint64(st.Uid), GID: uint64(st.Gid),
			Mode: strconv.FormatUint(uint64(mode), 8), Flags: strconv.FormatUint(uint64(st.Flags), 16), MetaFrom: "installer-sys.tsv",
			Source: "source/" + n.Name()}); err != nil {
			return err
		}
	}
	return nil
}

// addLayout adds the files of the Preboot and Recovery volumes, and the build manifests hao writes for Preboot.
func (m *maker) addLayout(ctx context.Context, boot, recovery *donor) error {
	files, lacks, err := m.resolve(ctx)
	if err != nil {
		return err
	}
	if lacks != nil {
		return missing(lacks)
	}
	for _, f := range files {
		d := recovery
		if f.volume == "preboot" {
			d = boot
		}
		r := &record{Role: f.volume, Path: f.to, Flags: "0", MetaFrom: "source-lstat-map", MappedFrom: f.from, MapPath: "GROUP/" + f.to, Source: "unpack/" + f.from}
		mode := uint32(0o644)
		if rel, ok := strings.CutPrefix(f.from, "tree/"); ok {
			a, ok := m.apple[rel]
			if !ok {
				return fmt.Errorf("Apple's list does not have %s", rel)
			}
			mode, r.Xattrs, r.Source = a.fileMode(), a.xattrs, f.from
		}
		r.Mode = strconv.FormatUint(uint64(mode), 8)
		if err := d.add(m.path(f.from), mode, r); err != nil {
			return err
		}
	}
	return m.addBuildManifests(boot)
}

// addBuildManifests adds Apple's build manifest without the Macs' software updates, which this is not.
func (m *maker) addBuildManifests(d *donor) error {
	b, err := os.ReadFile(m.path("zip", buildManifest))
	if err != nil {
		return err
	}
	var bm map[string]any
	if _, err := plist.Unmarshal(b, &bm); err != nil {
		return err
	}
	list, _ := bm["BuildIdentities"].([]any)
	bm["BuildIdentities"] = slices.DeleteFunc(list, func(id any) bool {
		one, _ := id.(map[string]any)
		info, _ := one["Info"].(map[string]any)
		return info["Variant"] == "Customer Software Update"
	})
	if b, err = coreplist.WritePlist(bm, false); err != nil {
		return err
	}
	src := m.path("BuildManifest.plist")
	if err := os.WriteFile(src, b, 0o644); err != nil {
		return err
	}
	for _, name := range []string{"cryptex1/current/BuildManifest.plist", "restore/BuildManifest.plist"} {
		if err := d.add(src, 0o644, &record{Role: "preboot", Path: name, Flags: "0", Mode: "644", MetaFrom: "source-lstat",
			Source: "unpack/zip/" + buildManifest, Transformed: "remove Customer Software Update identities; sorted XML plist"}); err != nil {
			return err
		}
	}
	return nil
}

// addCut adds the libraries that were cut out of the shared cache, each with the owner, mode and flags the recipe gives
// it, and the report of the cuts: every symbol bound, by dependency, and what the check found.
func (m *maker) addCut(d *donor) error {
	if !m.caches.cut {
		return errors.New("nothing was cut out of the shared cache")
	}
	if len(m.cuts) == 0 {
		return nil
	}
	report := map[string]any{}
	for _, c := range m.cuts {
		st, err := os.Lstat(c.file)
		if err != nil {
			return err
		}
		if err := d.add(c.file, uint32(st.Mode().Perm()), &record{Role: "system", Path: c.Path, UID: c.Metadata.UID, GID: c.Metadata.GID, Mode: c.Metadata.Mode,
			Flags: c.Metadata.Flags, MetaFrom: "recipe cache_images", Source: "cache/" + c.Family + ":/" + c.Path, Extraction: "cache-images.json"}); err != nil {
			return err
		}
		c.report.Cache.Directory = "cache" // by its part in the row, not its place on this Mac
		report[c.Path] = map[string]any{"cache": "cache", "family": c.Family, "main_sha256": c.main, "extraction": c.report, "verification": c.checked}
	}
	b := append(pyjson.Dumps(report, 2, true), '\n')
	f := filepath.Join(d.dir, "cache-images.json")
	return errors.Join(os.WriteFile(f, b, 0o644), os.Chmod(f, 0o644))
}

// write writes the manifest of D, whose files are all hashed.
func (m *maker) write(d *donor, from origin) error {
	out := manifest{Entries: d.records, Operation: d.operation, Origin: from, Policy: m.recipe.Policy, Roles: m.recipe.ImageRoles, Schema: 1, Totals: map[string]*total{}}
	if d.operation == "driverkit" {
		out.DriverKit = m.recipe.DriverKit.Required
	}
	for _, r := range d.records {
		t := out.Totals[r.Role]
		if t == nil {
			t = &total{}
			out.Totals[r.Role] = t
		}
		switch r.Kind {
		case "directory":
			t.Directories++
		case "symlink":
			t.Symlinks++
		default:
			t.Files++
			t.Bytes += r.Size
		}
	}
	b := append(pyjson.Dumps(out, 2, true), '\n')
	f := filepath.Join(d.dir, "manifest.json")
	return errors.Join(os.WriteFile(f, b, 0o644), os.Chmod(f, 0o644))
}
