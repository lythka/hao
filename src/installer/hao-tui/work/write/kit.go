package write

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/write/kitlayout"
)

// Record is what the drive says about itself in stick.json, besides what the writer finds out.
type Record struct {
	Created      string // 2026-12-08T10:00:00, this Mac's time
	Model        string
	Target       string
	Assembly     string // its name, or the path of a composed target's assembly file
	GoldenBuild  string
	DonorBuild   string
	BaseSystem   string // the file name of the Recovery it was made from
	HaoCommit    string
	Profile      string
	Unproven     []string // why the install launcher passes --unproven
	BuildOnDrive bool     // the install launcher passes --build-on-drive
}

func (r Record) fill(m map[string]any) {
	var commit any // null when it is not known, as before
	if r.HaoCommit != "" {
		commit = r.HaoCommit
	}
	maps.Copy(m, map[string]any{"schema": 1, "created": r.Created, "model": r.Model, "target": r.Target, "assembly": r.Assembly,
		"golden_build": r.GoldenBuild, "donor_build": r.DonorBuild, "basesystem": r.BaseSystem, "hao_commit": commit,
		"unproven": append([]string{}, r.Unproven...), "build_on_drive": r.BuildOnDrive})
	if r.Profile != "" {
		m["profile"] = r.Profile
	}
}

// Kit is what HAO holds.
type Kit struct {
	Staged  string            // the installation files golden-run --stage-kit put together (its share folder, with kit.json)
	Rows    []Row             // the rows whose files are on the drive already; Staged has links to them
	Hao     string            // this hao's folder: a release's, or a checkout
	App     string            // the universal Go hao-app binary copied to HAO/hao-app for install and report
	Release string            // the verified release.json, its .sig and SHA256SUMS beside it; empty in a checkout
	Startup string            // installer-boot.tar, kept for writing the startup files again
	Tools   map[string]string // the disk writer, name → file, for a drive that builds macOS on itself
	Record  Record
}

var (
	haoSkips = []string{"store", ".git", "__pycache__", ".DS_Store", ".claude"}
)

// WriteKit is work.StepWrite: hao, the installation files around what is on the drive already, the launchers, the release
// and stick.json, flushed. The drive is an installer only after Verify.
func (d *Drive) WriteKit(ctx context.Context, rep *work.Report, k Kit) error {
	return d.stop(ctx, "the installation files could not be written to the USB drive", d.writeKit(ctx, rep, k))
}

func (d *Drive) writeKit(ctx context.Context, rep *work.Report, k Kit) error {
	if err := d.Check(ctx); err != nil {
		return err
	}
	v := d.kit()
	staged, err := openSource(ctx, k.Staged, func(name string, info fs.FileInfo) bool { return kitlayout.Skip(name, info.IsDir()) })
	if err != nil {
		return err
	}
	defer staged.root.Close()
	kitJSON, err := staged.root.ReadFile("kit.json")
	if err != nil {
		return fmt.Errorf("%s holds no installation files (no kit.json): %w", k.Staged, err)
	}
	for _, r := range k.Rows { // before anything is written: a kit staged without the links has its own copy of the images
		if !slices.ContainsFunc(staged.entries, func(e entry) bool { return e.isLink() && path.Base(e.name) == r.Name }) {
			return fmt.Errorf("the installation files do not use %s from the drive", r.Name)
		}
	}
	hao, err := d.openHao(ctx, k.Hao)
	if err != nil {
		return err
	}
	defer hao.root.Close()
	rep.Phase("writing", bytesOf(hao.entries)+bytesOf(staged.entries))
	if _, err := v.copyTree(ctx, rep, hao, "hao", nil); err != nil {
		return err
	}
	twins, err := v.copyTree(ctx, rep, staged, "kit", d.adopt(staged, k.Rows))
	if err != nil {
		return err
	}
	if err := v.root.RemoveAll(buildDir); err != nil {
		return err
	}
	rec := k.Record
	if filepath.IsAbs(rec.Assembly) { // composed outside hao: carried with it. A path of this Mac never reaches the drive.
		if rec.Assembly, err = d.carryComposed(ctx, rec.Assembly); err != nil {
			return err
		}
	}
	if k.App != "" {
		if _, err := v.copyPath(ctx, nil, k.App, "hao-app", 0o755); err != nil {
			return err
		}
	}
	for name, text := range launchers(rec) {
		if _, err := v.put(ctx, nil, name, strings.NewReader(text), meta{mode: 0o755}); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(k.Tools)) {
		if _, err := v.copyPath(ctx, nil, k.Tools[name], path.Join("ssdtools", name), 0o755); err != nil {
			return err
		}
	}
	if err := d.common(ctx, k.Release); err != nil {
		return err
	}
	if k.Startup != "" {
		if _, err := v.copyPath(ctx, nil, k.Startup, "installer-boot.tar", 0o644); err != nil {
			return err
		}
	}
	rec.fill(d.record)
	size, err := v.bytesOn(ctx, "kit")
	if err != nil {
		return err
	}
	links, made := [][]string{}, []string{}
	for _, t := range twins {
		links = append(links, []string{t.name, t.first})
	}
	for _, r := range d.rows {
		made = append(made, r.places...)
	}
	slices.Sort(made)
	files := 0
	for _, e := range staged.entries {
		if e.info.Mode().IsRegular() {
			files++
		}
	}
	kernel := map[string]any{"source": "linked by hao install on the target, as root (Tahoe kmutil + its x86_64 collection builder)"}
	if found, _ := fs.Glob(staged.root.FS(), "hooks/*darwin27-kernel/prelinked/prelinked.json"); len(found) > 0 {
		var p struct {
			Key any `json:"key"`
		}
		b, err := staged.root.ReadFile(found[0])
		if err = errors.Join(err, json.Unmarshal(b, &p)); err != nil {
			return fmt.Errorf("%s: %w", found[0], err)
		}
		kernel = map[string]any{"source": "prelinked", "key": p.Key}
	}
	maps.Copy(d.record, map[string]any{"kit_json_sha256": work.SHA256(kitJSON), "kit_bytes": size, "hard_links": links,
		"made_on_drive": made, "kit_files_verified": files, "kernel_collections": kernel})
	d.ours = []string{"hao", "kit", "ssdtools"}
	return d.finish(ctx, rep)
}

// common is what every drive has: the folder for reports, and the release the Mac checks again before it installs.
func (d *Drive) common(ctx context.Context, release string) error {
	v := d.kit()
	if err := v.folder("reports"); err != nil {
		return err
	}
	d.record["release_sha256"] = nil
	if release == "" {
		return nil
	}
	sum, err := v.copyPath(ctx, nil, release, "release.json", 0o644)
	if err != nil {
		return err
	}
	d.record["release_sha256"] = sum
	for name, from := range map[string]string{"release.json.sig": release + ".sig", "SHA256SUMS": filepath.Join(filepath.Dir(release), "SHA256SUMS")} {
		if info, err := os.Stat(from); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if _, err := v.copyPath(ctx, nil, from, name, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// finish writes stick.json, takes write access from everyone else and flushes.
func (d *Drive) finish(ctx context.Context, rep *work.Report) error {
	v := d.kit()
	if _, err := v.put(ctx, nil, "stick.json", bytes.NewReader(append(pyjson.Dumps(d.record, 1, true), '\n')), meta{mode: 0o644}); err != nil {
		return err
	}
	if err := v.closeTree(ctx); err != nil {
		return err
	}
	if err := v.flush(ctx); err != nil {
		return err
	}
	rep.Note(fmt.Sprintf("%d files", len(v.paths)))
	return nil
}

// closeTree makes the volume's top and everything on it writable by its owner only. A new Mac OS Extended volume's top is
// writable by its group, and hao install refuses installation files others can change.
func (v *volume) closeTree(ctx context.Context) error {
	if err := v.root.Chmod(".", 0o755); err != nil {
		return err
	}
	all, err := list(ctx, v.root, ".", systemName)
	if err != nil {
		return err
	}
	for _, e := range all {
		mode := e.info.Mode() &^ kitlayout.OtherWrite
		if e.info.IsDir() && (e.name == "kit" || strings.HasPrefix(e.name, "kit/")) {
			// A restrictive process umask may have removed traversal permissions
			// when making these directories. The installed kit specifies 0755.
			mode = fs.ModeDir | 0755
		}
		if !e.isLink() && e.info.Mode() != mode {
			if err := v.root.Chmod(e.name, mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// bytesOn is what TOP takes on the drive, each hard-linked file once.
func (v *volume) bytesOn(ctx context.Context, top string) (int64, error) {
	all, err := list(ctx, v.root, top, nil)
	seen := map[uint64]bool{}
	var n int64
	for _, e := range all {
		if e.info.Mode().IsRegular() && !seen[node(e.info)] {
			seen[node(e.info)] = true
			n += e.info.Size()
		}
	}
	return n, err
}

// openHao is hao's own folder: in a checkout the files git tracks, so nothing it ignores (notes, the store) reaches a
// drive; in a release's folder every file but the store and caches.
func (d *Drive) openHao(ctx context.Context, top string) (*source, error) {
	if _, err := os.Lstat(filepath.Join(top, ".git")); err != nil {
		return openSource(ctx, top, skipNames(haoSkips))
	}
	out, err := d.host.Run(ctx, "git", "-c", "safe.directory="+top, "-C", top, "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	names := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	// The key a candidate build was signed with, so the hao on the drive accepts its release, and the targets composed for
	// Macs without a reviewed one: git tracks neither.
	names = append(names, "tools/hao/data/candidate-keys.pub")
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	composed, err := list(ctx, root, "pipeline/composed", nil)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		root.Close()
		return nil, err
	}
	for _, e := range composed {
		if path.Ext(e.name) == ".json" && e.info.Mode().IsRegular() {
			names = append(names, e.name)
		}
	}
	slices.Sort(names)
	s := &source{root: root}
	for _, n := range slices.Compact(names) {
		first, _, _ := strings.Cut(n, "/")
		if n == "" || slices.Contains(haoSkips, first) {
			continue
		}
		e := entry{name: n}
		if e.info, err = root.Lstat(n); err != nil || e.info.IsDir() { // removed and not committed, or a submodule
			continue
		}
		if e.isLink() {
			if e.link, err = root.Readlink(n); err != nil {
				root.Close()
				return nil, err
			}
		}
		s.entries = append(s.entries, e)
	}
	return s, nil
}

// carryComposed copies the composed target ASSEMBLY belongs to (NAME/assemblies/FILE.json) into the hao on the drive and
// returns the name the launcher gives it there.
func (d *Drive) carryComposed(ctx context.Context, assembly string) (string, error) {
	folder := filepath.Dir(filepath.Dir(assembly))
	if info, err := os.Stat(assembly); err != nil || !info.Mode().IsRegular() || filepath.Base(filepath.Dir(assembly)) != "assemblies" {
		return "", fmt.Errorf("%s is not a composed target's assembly (NAME/assemblies/FILE.json)", assembly)
	}
	s, err := openSource(ctx, folder, func(name string, info fs.FileInfo) bool {
		return !info.IsDir() && (path.Ext(name) != ".json" || !info.Mode().IsRegular())
	})
	if err != nil {
		return "", err
	}
	defer s.root.Close()
	to := path.Join("pipeline/composed", filepath.Base(folder))
	for _, e := range s.entries {
		if !e.info.IsDir() {
			if _, err := d.kit().copyPath(ctx, nil, filepath.Join(folder, e.name), path.Join("hao", to, e.name), 0o644); err != nil {
				return "", err
			}
		}
	}
	return path.Join(to, "assemblies", filepath.Base(assembly)), nil
}

// launcher runs HAO's universal Go binary directly with no Python.
const launcher = `#!/bin/sh
# WHAT, from the stick: hao-app CMD (universal Go binary, no Python).
D=$(cd "$(dirname "$0")" && pwd)
export HAO_STICK=$D
BIN=$D/hao-app
# Run the binary from memory: the install first reads the whole drive to check it, and a page of a running
# program read back from a USB drive under that load can fail (SIGBUS). Where /private/var/tmp is not writable, as is.
M=
case " $* " in *" --quiet "*|*" --log json "*) ;; *) printf 'Starting hao CMD...\n' ;; esac
if [ -w /private/var/tmp ]; then
    M=$(mktemp -d /private/var/tmp/hao-bin.XXXXXXXX) || exit 1
    trap 'rm -rf "$M"' EXIT
    if cp "$BIN" "$M/hao-app" 2>/dev/null && chmod 755 "$M/hao-app" 2>/dev/null; then BIN=$M/hao-app; fi
fi
"$BIN" CMD ARGS"$@"
exit $?
`

// launchers are HAO's two commands for the Recovery's Terminal, by name.
func launchers(r Record) map[string]string {
	install := `--kit "$D/kit" `
	if r.Assembly != "" {
		install += "--assembly " + shellQuote(r.Assembly) + " "
	}
	if len(r.Unproven) > 0 {
		install += "--unproven "
	}
	if r.BuildOnDrive {
		install += "--build-on-drive "
	}
	fill := func(what, cmd, args string) string {
		return strings.NewReplacer("WHAT", what, "CMD", cmd, "ARGS", args).Replace(launcher)
	}
	return map[string]string{
		"install": fill("Install macOS 27", "install", install),
		"report":  fill("A report for a GitHub issue", "report", `--output "$D/reports/hao-report-$(date +%Y%m%d-%H%M%S).txt" `),
	}
}

var shellSafe = regexp.MustCompile(`^[a-zA-Z0-9@%+=:,./_-]+$`)

// shellQuote is Python's shlex.quote.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
