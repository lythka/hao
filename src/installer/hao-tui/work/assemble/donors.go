package assemble

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// The layers between the volumes and the recipes, and the ones after them: the Data template, the firmlinks, Tahoe's
// extensions and native roots, the Intel kexts of the KDK and the Darwin 27 kernel file (golden-pristine.sh finalize);
// Tahoe's Preboot and Recovery files and the OpenCore partition; OCLP's hardware overlay; the snapshot; the exported
// OpenCore partition. Donor folders are installed as src/host-tools/tahoe-donors/make install-* installs them.

func init() {
	layerFuncs["golden-finalize"] = (*assembler).finalize
	layerFuncs["boot-and-esp"] = (*assembler).bootstrap
	layerFuncs["hardware"] = (*assembler).hardware
	layerFuncs["snapshot"] = (*assembler).snapshot
	layerFuncs["efi-bundle"] = (*assembler).exportEFI
}

// fatCopy copies onto the FAT ESP with data only. A Recovery runs no doubleagentd, the daemon that stores a FAT volume's
// extended attributes and access lists, so ditto's defaults fail there with "Attribute not found".
var fatCopy = []string{"ditto", "--norsrc", "--noextattr", "--noacl"}

// kit runs a program or script of the kit with the recipes' environment.
func (a *assembler) kit(ctx context.Context, env map[string]string, argv ...string) error {
	if env == nil {
		env = a.environment
	}
	_, err := a.cmd.call(ctx, Call{Argv: argv, Env: env})
	return err
}

// firmlink is one line of usr/share/firmlinks: a folder of the System that shows a folder of Data.
type firmlink struct{ source, target string }

// firmlinks reads the System's own list as golden-pristine.sh reads it, each line checked.
func firmlinks(system *os.Root) ([]firmlink, error) {
	f, err := vol.OpenPlain(system, "usr/share/firmlinks")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := vol.ReadAll(f, 1<<20)
	if err != nil {
		return nil, err
	}
	bad := func(s string, patterns ...string) bool {
		for _, p := range patterns {
			switch {
			case strings.HasPrefix(p, "*") && strings.HasSuffix(p, "*"):
				if strings.Contains(s, p[1:len(p)-1]) {
					return true
				}
			case strings.HasPrefix(p, "*"):
				if strings.HasSuffix(s, p[1:]) {
					return true
				}
			case strings.HasSuffix(p, "*"):
				if strings.HasPrefix(s, p[:len(p)-1]) {
					return true
				}
			case s == p:
				return true
			}
		}
		return false
	}
	var links []firmlink
	for line := range strings.SplitSeq(string(data), "\n") {
		source, target, _ := strings.Cut(strings.TrimLeft(line, "\t"), "\t")
		target = strings.Trim(target, "\t")
		if source == "" || strings.HasPrefix(source, "#") {
			continue
		}
		if !strings.HasPrefix(source, "/") {
			return nil, errors.New("firmlink source is not absolute: " + source)
		}
		if bad(source, "/", "*/../*", "*/..", "*/./*", "*/.", "*//*") {
			return nil, errors.New("invalid firmlink source: " + source)
		}
		if bad(target, "", "/*", "..", "../*", "*/../*", "*/..", "./*", "*/./*", "*/.", "*//*") {
			return nil, errors.New("invalid firmlink target: " + target)
		}
		links = append(links, firmlink{source, target})
	}
	return links, nil
}

// kdkPrepare is how golden-pristine.sh starts the pinned preparer, which leaves out debug symbols and thins the kexts.
const kdkPrepare = `import json,runpy,sys; print(json.dumps(runpy.run_path(sys.argv[1])["prepare"](sys.argv[2],sys.argv[3]),indent=2))`

// finalize fills Data from the System's template, sets the firmlinks (or lists them for the target), installs Tahoe's
// extensions, the Intel kexts of the KDK, the Darwin 27 kernel file and Tahoe's native roots.
func (a *assembler) finalize(ctx context.Context, rep *work.Report) error {
	c := a.config
	sys, data := a.mounts["system"], a.mounts["data"]
	for _, p := range []string{sys, data} {
		if real, err := filepath.EvalSymlinks(p); err != nil || real == "/" || real == "/System/Volumes/Data" {
			return errors.Join(err, errors.New("System and Data must be separate offline output roots"))
		}
	}
	if strings.HasPrefix(sys+"/", data+"/") || strings.HasPrefix(data+"/", sys+"/") {
		return errors.New("System/Data roots overlap")
	}
	if c.FL == "" || c.Kernel == "" || c.KDK == "" || c.KDKPreparer == "" || c.Donors["extensions"] == "" {
		return errors.New("finalize input missing")
	}
	if err := a.cmd.run(ctx, "diskutil", "enableOwnership", data); err != nil {
		return err
	}
	rep.Item("Data template")
	if err := a.cmd.run(ctx, "ditto", "--rsrc", "--extattr", "--acl", filepath.Join(sys, "System/Library/Templates/Data"), data); err != nil {
		return err
	}
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	dataRoot, err := a.root(ctx, "data")
	if err != nil {
		return err
	}
	rep.Item("firmlinks")
	links, err := firmlinks(system)
	if err != nil {
		return err
	}
	later := slices.Contains(a.finish, "firmlinks")
	listed := ""
	for _, l := range links {
		// Apple's list has anchors a System may not have (AppleInternal)
		if _, err := system.Lstat(l.source[1:]); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if st, err := dataRoot.Stat(l.target); err != nil || !st.IsDir() {
			if err := dataRoot.MkdirAll(l.target, 0o755); err != nil {
				return err
			}
			if err := dataRoot.Chmod(l.target, 0o755); err != nil {
				return err
			}
		}
		if later {
			listed += l.source + "\t" + l.target + "\n"
		} else if err := a.kit(ctx, nil, c.FL, "set", sys+l.source, l.target); err != nil {
			return err
		}
	}
	if later { // checked and not set: the target's finish sets them
		if err := os.WriteFile(filepath.Join(a.work, firmlinksFile), []byte(listed), 0o644); err != nil {
			return err
		}
	}
	rep.Item("Tahoe extensions")
	if err := a.installDonor(ctx, rep, c.Donors["extensions"], system, "extensions"); err != nil {
		return err
	}
	rep.Item("Intel kexts of the KDK")
	if err := a.intelKDK(ctx, sys); err != nil {
		return err
	}
	// The only install of the Darwin 27 x86_64 kernel file. It belongs to the base because the hardware overlay reads its
	// Darwin version; the recipe darwin27-kernel later links the collections around it.
	rep.Item("Darwin 27 kernel")
	if err := a.installKernel(ctx, rep, system); err != nil {
		return err
	}
	if native := c.Donors["native"]; native != "" {
		rep.Item("Tahoe native roots")
		if err := a.installDonor(ctx, rep, native, system, "system"); err != nil {
			return err
		}
	}
	return a.cmd.run(ctx, "sync")
}

func (a *assembler) intelKDK(ctx context.Context, sys string) (err error) {
	c := a.config
	if sum, herr := fileSHA256(c.KDKPreparer); herr == nil {
		a.cmd.say("KDK preparer: " + c.KDKPreparer + " " + sum)
	}
	scratch := filepath.Join(a.work, "kdk")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	out := filepath.Join(scratch, "kdk-intel")
	if err := a.kit(ctx, nil, c.Python, "-I", "-c", kdkPrepare, c.KDKPreparer, filepath.Join(c.KDK, "System/Library/Extensions"), out); err != nil {
		return err
	}
	// only the new local copy gets its owner; the kit is never changed
	if err := a.cmd.run(ctx, "chown", "-R", "root:wheel", out); err != nil {
		return err
	}
	// ditto merges: existing files replaced, nothing deleted; as root it keeps owners, modes and attributes
	return a.cmd.run(ctx, "ditto", "--rsrc", "--extattr", "--acl", out, filepath.Join(sys, "System/Library/Extensions"))
}

func fileSHA256(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

const kernelPath = "System/Library/Kernels/kernel"

// installKernel puts the kit's kernel file at System/Library/Kernels/kernel as a new file, root:wheel 0644.
func (a *assembler) installKernel(ctx context.Context, rep *work.Report, system *os.Root) error {
	if err := system.MkdirAll(path.Dir(kernelPath), 0o755); err != nil {
		return err
	}
	if _, err := system.Lstat(kernelPath); err == nil {
		if err := unlock(system, kernelPath); err != nil {
			return err
		}
		if err := system.Remove(kernelPath); err != nil {
			return err
		}
	}
	// the kit's file itself: a link in its place is not followed
	src, err := os.OpenFile(a.config.Kernel, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	if _, err := copyNew(ctx, rep, system, kernelPath, src); err != nil {
		return err
	}
	n, err := vol.At(system, kernelPath)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := asRoot(func() error { return n.Chown(0, 0) }); err != nil {
		return err
	}
	return n.Chmod(0o644)
}

// asRoot does what only root can do. Every real build is root's; an ordinary account's test leaves owners as they are.
func asRoot(fn func() error) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return fn()
}

// copyNew writes R to the new file NAME of ROOT and returns its sha256. A file or link that is there is an error.
func copyNew(ctx context.Context, rep *work.Report, root *os.Root, name string, r io.Reader) (string, error) {
	dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	buf := make([]byte, 8<<20)
	for {
		if err := context.Cause(ctx); err != nil {
			dst.Close()
			return "", err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			if _, err := dst.Write(buf[:n]); err != nil {
				dst.Close()
				return "", err
			}
			rep.Add(int64(n))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			dst.Close()
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), dst.Close()
}

// unlock takes the flags off NAME, and off everything in it, that stop it from being replaced: links are not followed.
func unlock(root *os.Root, name string) error {
	one := func(rel string) error {
		n, err := vol.At(root, rel)
		if err != nil {
			return err
		}
		defer n.Close()
		st, err := n.Lstat()
		if err != nil || st.Flags&vol.FlagsLocked == 0 {
			return err
		}
		return n.Chflags(st.Flags &^ vol.FlagsLocked)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return one(name)
	}
	// a locked folder cannot be changed inside: folders first, on the way down
	return fs.WalkDir(root.FS(), name, func(rel string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return one(rel)
	})
}

// donorRow is one entry of a donor folder's manifest: a file, link or folder with everything an unprivileged copy cannot
// carry.
type donorRow struct {
	Role       string            `json:"role"`
	Path       string            `json:"path"`
	Kind       string            `json:"kind"`
	UID        int               `json:"uid"`
	GID        int               `json:"gid"`
	Mode       string            `json:"mode"`
	Flags      string            `json:"flags"`
	MtimeNS    *int64            `json:"mtime_ns"`
	Xattrs     map[string]string `json:"xattrs"`
	LinkTarget string            `json:"link_target"`
	SHA256     string            `json:"sha256"`
}

type donorManifest struct {
	Entries  []donorRow `json:"entries"`
	Policy   string     `json:"replacement_policy"`
	Required []string   `json:"required_driverkit_families"`
}

func depth(p string) int { return strings.Count(p, "/") + 1 }

// installDonor installs the entries of ROLE from the donor folder ARTIFACT into ROOT, with the owners, modes, attributes
// and flags its manifest records. What a declared top entry replaces is removed first, whole. Every file is compared with
// its sha256 while it is copied, and the payload's file itself is read: a link in its place is refused.
func (a *assembler) installDonor(ctx context.Context, rep *work.Report, artifact string, root *os.Root, role string) error {
	if artifact == "" {
		return fmt.Errorf("the kit names no donor folder for %s", role)
	}
	art, err := os.OpenRoot(artifact)
	if err != nil {
		return err
	}
	defer art.Close()
	f, err := vol.OpenPlain(art, "manifest.json")
	if err != nil {
		return err
	}
	data, err := vol.ReadAll(f, 1<<30)
	f.Close()
	if err != nil {
		return err
	}
	var manifest donorManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("%s: its manifest cannot be read: %w", artifact, err)
	}
	var rows []donorRow
	for _, r := range manifest.Entries {
		if r.Role != role {
			continue
		}
		clean := path.Clean(r.Path)
		if r.Path == "" || strings.HasPrefix(r.Path, "/") || clean == "." || slices.Contains(strings.Split(r.Path, "/"), "..") {
			return errors.New("expected relative donor path: " + r.Path)
		}
		r.Path = clean
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return errors.New("artifact has no requested donor role: " + role)
	}
	if manifest.Policy != "" && manifest.Policy != "replace-maximal-declared-roots" {
		return errors.New("unsupported donor replacement policy")
	}
	slices.SortStableFunc(rows, func(x, y donorRow) int {
		if d := depth(x.Path) - depth(y.Path); d != 0 {
			return d
		}
		return strings.Compare(x.Path, y.Path)
	})
	declared := map[string]bool{}
	for _, r := range rows {
		declared[r.Path] = true
	}
	for _, r := range rows {
		below := false
		for p := path.Dir(r.Path); p != "."; p = path.Dir(p) {
			below = below || declared[p]
		}
		if below {
			continue
		}
		if err := root.MkdirAll(path.Dir(r.Path), 0o755); err != nil {
			return err
		}
		if _, err := root.Lstat(r.Path); err == nil {
			if err := unlock(root, r.Path); err != nil {
				return err
			}
			if err := root.RemoveAll(r.Path); err != nil {
				return err
			}
		}
	}
	for _, r := range rows {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if err := root.MkdirAll(path.Dir(r.Path), 0o755); err != nil {
			return err
		}
		switch r.Kind {
		case "directory":
			if err := root.MkdirAll(r.Path, 0o755); err != nil {
				return err
			}
		case "symlink":
			if err := root.Symlink(r.LinkTarget, r.Path); err != nil {
				return err
			}
		case "file":
			src, err := vol.OpenPlain(art, path.Join("payload", role, r.Path))
			if err != nil {
				return err
			}
			sum, err := copyNew(ctx, rep, root, r.Path, src)
			src.Close()
			if err != nil {
				return err
			}
			if sum != r.SHA256 {
				return errors.New("donor file differs from manifest: " + path.Join(artifact, "payload", role, r.Path))
			}
		default:
			return errors.New("unknown donor entry kind: " + r.Kind)
		}
	}
	for _, r := range slices.Backward(rows) { // what is inside before the folder that holds it
		if err := donorMetadata(root, r); err != nil {
			return fmt.Errorf("/%s: %w", r.Path, err)
		}
	}
	return nil
}

func donorMetadata(root *os.Root, r donorRow) error {
	n, err := vol.At(root, r.Path)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := n.Chown(r.UID, r.GID); err != nil {
		return err
	}
	mode, err := strconv.ParseUint(r.Mode, 8, 32)
	if err != nil {
		return fmt.Errorf("mode %q", r.Mode)
	}
	if err := n.Chmod(uint32(mode)); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(r.Xattrs)) {
		value, err := hex.DecodeString(r.Xattrs[name])
		if err != nil {
			return fmt.Errorf("attribute %s is no hexadecimal", name)
		}
		if err := n.Setxattr(name, value, false); err != nil {
			return fmt.Errorf("attribute %s: %w", name, err)
		}
	}
	if r.MtimeNS != nil {
		ts := unix.NsecToTimespec(*r.MtimeNS)
		if err := unix.UtimesNanoAt(n.Fd(), n.Leaf, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	flags, err := strconv.ParseUint(r.Flags, 16, 32)
	if err != nil {
		return fmt.Errorf("flags %q", r.Flags)
	}
	st, err := n.Lstat()
	if err != nil {
		return err
	}
	// as the System copy: the file's own compression state stays, and a firmlink is made by APFS
	return n.Chflags(metadataFlags(uint32(flags), st.Flags, true))
}

// bootstrap installs Tahoe's Intel Preboot and Recovery files into the group's folders, and copies the generated OpenCore
// partition.
func (a *assembler) bootstrap(ctx context.Context, rep *work.Report) error {
	for _, role := range []string{"preboot", "recovery"} {
		artifact := a.config.Donors[map[string]string{"preboot": "boot", "recovery": "recovery"}[role]]
		if artifact == "" {
			return fmt.Errorf("the kit names no donor folder for %s", role)
		}
		volume, err := a.root(ctx, role)
		if err != nil {
			return err
		}
		if _, err := volume.Lstat(a.group); err == nil { // a resumed run: what the failed attempt wrote goes first
			if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(a.mounts[role], a.group)); err != nil {
				return err
			}
		}
		if err := volume.Mkdir(a.group, 0o755); err != nil {
			return err
		}
		folder, err := volume.OpenRoot(a.group)
		if err != nil {
			return err
		}
		rep.Item("Tahoe " + role + " files")
		err = a.installDonor(ctx, rep, artifact, folder, role)
		folder.Close()
		if err != nil {
			return err
		}
	}
	rep.Item("OpenCore")
	return a.cmd.run(ctx, append(slices.Clone(fatCopy), a.config.ESP, a.mounts["esp"])...)
}

var baseVolumes = []string{"system", "data", "preboot", "recovery"}

// hardware applies OCLP's legacy hardware overlay with the kit's program, or says that the target selects none.
func (a *assembler) hardware(ctx context.Context, _ *work.Report) error {
	c := a.config
	report := filepath.Join(a.work, "hardware.json")
	if c.Hardware == nil {
		text := pyjson.Dumps(pyjson.New().Set("overlay", nil).Set("why", "the target selects no OCLP patch sets"), 2, false)
		if err := os.WriteFile(report, append(text, '\n'), 0o644); err != nil {
			return err
		}
		a.cmd.say("hardware: no OCLP hardware overlay (the target selects no patch sets)")
	} else if err := a.kit(ctx, nil, c.Python, "-I", c.Hardware.Tool, "apply", "--artifact", c.Hardware.Artifact,
		"--system-root", a.mounts["system"], "--data-root", a.mounts["data"], "--report", report); err != nil {
		return err
	}
	return a.fixOwners(ctx, "base layers", baseVolumes)
}

// unknownID is the uid and gid of _unknown: a file read from a volume mounted without owners (the installer drive in the
// Recovery) has them, and ditto keeps them. No file of a macOS system belongs to them.
const unknownID = 99

// ownerOf reads a node's owner; a test puts another one here.
var ownerOf = func(st unix.Stat_t) (uid, gid uint32) { return st.Uid, st.Gid }

// fixedOwners gives root every uid and wheel every gid that is _unknown under ROOT, on its own device, links themselves,
// with CHOWN. It returns how many entries changed. 2639 Tahoe kexts were 99:99 once, and kmutil refused them all.
func fixedOwners(ctx context.Context, root *os.Root, chown func(n vol.Node, uid, gid int) error) (int, error) {
	changed := 0
	var device int32
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		n, err := vol.At(root, name)
		if err != nil {
			return err
		}
		defer n.Close()
		st, err := n.Lstat()
		if err != nil {
			return err
		}
		if name == "." {
			device = st.Dev
		}
		if uid, gid := ownerOf(st); uid == unknownID || gid == unknownID {
			u, g := -1, -1
			if uid == unknownID {
				u = 0
			}
			if gid == unknownID {
				g = 0
			}
			if err := chown(n, u, g); err != nil {
				return err
			}
			changed++
		}
		if d.IsDir() && st.Dev != device {
			return fs.SkipDir
		}
		return nil
	})
	return changed, err
}

func (a *assembler) fixOwners(ctx context.Context, when string, keys []string) error {
	counts := pyjson.New()
	var said []string
	for _, key := range keys {
		if !slices.Contains(a.mounted, key) {
			continue
		}
		root, err := a.root(ctx, key)
		if err != nil {
			return err
		}
		n, err := fixedOwners(ctx, root, vol.Node.Chown)
		if err != nil {
			return err
		}
		counts.Set(key, n)
		if n > 0 {
			said = append(said, fmt.Sprintf("%s %d", key, n))
		}
	}
	if _, ok := a.owners[when]; !ok {
		a.ownersOrder = append(a.ownersOrder, when)
	}
	a.owners[when] = counts
	if len(said) > 0 {
		a.cmd.say(when + ": _unknown (99) owners set to root:wheel: " + strings.Join(said, ", "))
	}
	return nil
}

// snapshotCommand is the bless that snapshots SYSTEM and makes the snapshot the boot root. Intel bless (a Recovery on the
// target) refuses --create-snapshot without --bootefi, so it takes OCLP's form, which also finds the Preboot volume
// itself; Apple silicon keeps --mount.
func snapshotCommand(system, machine string) []string {
	if machine == "x86_64" {
		return []string{"bless", "--folder", filepath.Join(system, "System/Library/CoreServices"), "--bootefi", "--create-snapshot"}
	}
	return []string{"bless", "--mount", system, "--create-snapshot"}
}

const coreServices = "System/Library/CoreServices"

// snapshot checks the set-ID files, updates Preboot, blesses the System and takes the boot snapshot, or leaves the
// snapshot to the target's finish.
func (a *assembler) snapshot(ctx context.Context, _ *work.Report) error {
	if err := a.fixOwners(ctx, "recipes", baseVolumes); err != nil {
		return err
	}
	sys := a.mounts["system"]
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	// before the seal: a System that lost a set-ID mode is never snapshotted, and without its record nothing is sealed
	data, err := os.ReadFile(filepath.Join(a.work, "set-id.json"))
	if err != nil {
		return errors.New("missing System set-ID record; refusing to seal")
	}
	expected, err := parseSetID(data)
	if err != nil {
		return err
	}
	if bad := checkSetID(expected, system); len(bad) > 0 {
		return fmt.Errorf("%d set-user-ID/set-group-ID files differ from the macOS 27 System (diag#0057), not sealed: %s",
			len(bad), strings.Join(bad[:min(8, len(bad))], "; "))
	}
	a.cmd.say(fmt.Sprintf("%d set-ID files keep their mode and owner", len(expected)))
	if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(sys, ".Spotlight-V100")); err != nil {
		return err
	}
	if err := a.cmd.run(ctx, "diskutil", "apfs", "updatePreboot", a.devices["system"]); err != nil {
		return err
	}
	if err := a.refreshMount(ctx, "preboot"); err != nil {
		return err
	}
	preboot, err := a.root(ctx, "preboot")
	if err != nil {
		return err
	}
	version := filepath.Join(sys, coreServices, "SystemVersion.plist")
	for _, rel := range []string{coreServices + "/SystemVersion.plist", "boot/" + coreServices + "/SystemVersion.plist", "cryptex1/current/SystemVersion.plist"} {
		if err := preboot.MkdirAll(path.Join(a.group, path.Dir(rel)), 0o755); err != nil {
			return err
		}
		if err := a.cmd.run(ctx, "ditto", version, filepath.Join(a.mounts["preboot"], a.group, rel)); err != nil {
			return err
		}
	}
	if err := a.cmd.run(ctx, "bless", "--folder", filepath.Join(sys, coreServices), "--bootefi", "--label", a.config.Name); err != nil {
		return err
	}
	for _, name := range []string{".disk_label", ".disk_label_2x"} {
		if err := system.Remove(path.Join(coreServices, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for name, value := range map[string]string{".root_uuid": a.group, ".disk_label.contentDetails": a.config.Name} {
		at := path.Join(a.group, coreServices, name)
		if err := preboot.WriteFile(at, []byte(value), 0o644); err != nil {
			return err
		}
		if err := preboot.Chmod(at, 0o644); err != nil {
			return err
		}
	}
	if err := a.unmount(ctx, a.mounts["preboot"]); err != nil {
		return err
	}
	a.unmounted("preboot")
	if slices.Contains(a.finish, "snapshot") {
		// the target's finish takes it, after the changes to the System it makes
		a.cmd.say("the boot snapshot is left to the target's finish")
	} else if err := a.cmd.run(ctx, snapshotCommand(sys, a.build.machine)...); err != nil {
		return err
	}
	state, err := a.snapshotState(ctx)
	if err != nil {
		return err
	}
	a.snapshotRecord = state
	return nil
}

// readPlist reads a property list, XML or binary, as a dictionary.
func readPlist(data []byte) (map[string]any, error) {
	var v map[string]any
	if _, err := plist.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return v, nil
}

func rootFile(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := vol.OpenPlain(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return vol.ReadAll(f, limit)
}

// exportEFI delivers the final OpenCore partition beside the image, with a manifest, for installation after the image is
// restored.
func (a *assembler) exportEFI(ctx context.Context, rep *work.Report) error {
	destination := filepath.Join(a.work, "boot-efi")
	if err := os.Mkdir(destination, 0o755); err != nil {
		return err
	}
	payload := filepath.Join(destination, "payload")
	if err := a.cmd.run(ctx, append(slices.Clone(fatCopy), a.mounts["esp"], payload)...); err != nil {
		return err
	}
	// Every OpenCore setting needs a recorded reason, on the partition as the last post left it: hao-opencore's own
	// check, once more on the final copy.
	repaired := false
	for _, post := range a.config.Posts {
		if post.Name == "hao-opencore" {
			repaired = true
			if err := a.kit(ctx, nil, a.config.Python, "-I", "-B", filepath.Join(post.Folder, "src/config_reasons.py"), "check",
				filepath.Join(payload, "EFI/OC/config.plist"), "--kexts", filepath.Join(payload, "EFI/OC/Kexts")); err != nil {
				return err
			}
		}
	}
	out, err := os.OpenRoot(payload)
	if err != nil {
		return err
	}
	defer out.Close()
	data, err := rootFile(out, "EFI/OC/config.plist", 64<<20)
	if err != nil {
		return err
	}
	config, err := readPlist(data)
	if err != nil {
		return fmt.Errorf("the OpenCore configuration cannot be read: %w", err)
	}
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	if data, err = rootFile(system, coreServices+"/SystemVersion.plist", 1<<20); err != nil {
		return err
	}
	version, err := readPlist(data)
	if err != nil {
		return fmt.Errorf("SystemVersion.plist cannot be read: %w", err)
	}
	collection, err := hashFile(system, "System/Library/KernelCollections/BootKernelExtensions.kc", rep.Add)
	if err != nil {
		return err
	}
	files := pyjson.New()
	err = fs.WalkDir(out.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return errors.New("unexpected symlink in FAT EFI payload: " + filepath.Join(payload, name))
		}
		if d.Type().IsRegular() {
			sum, err := hashFile(out, name, rep.Add)
			files.Set(name, sum)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	// some upstream configurations embed binary hardware probes: only what JSON can say goes into the manifest
	revision, model := pyjson.New(), any(nil)
	if r, ok := config["#Revision"].(map[string]any); ok {
		for _, k := range slices.Sorted(maps.Keys(r)) {
			switch v := r[k].(type) {
			case string, bool:
				revision.Set(k, v)
			case int64:
				revision.Set(k, v)
			case uint64:
				revision.Set(k, int64(v))
			}
		}
		if m, ok := r["Original-Model"].(string); ok {
			model = m
		}
	}
	manifest := pyjson.New().Set("schema", 1).Set("kind", "hao-prepared-efi").Set("os_build", version["ProductBuildVersion"]).
		Set("model", model).Set("kernel_collection_sha256", collection).Set("opencore_revision", revision).
		Set("kernel_repairs_applied", repaired).Set("files", files).
		Set("installation", "Install this complete payload after restoring its matching OS image. Do not regenerate a stock OCLP EFI over it.")
	return os.WriteFile(filepath.Join(destination, "manifest.json"), append(pyjson.Dumps(manifest, 2, false), '\n'), 0o644)
}

// holeMap is the holes of F as [start, end) pairs; none when the file system cannot report them.
func holeMap(f *os.File) [][2]int64 {
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	size := st.Size()
	var holes [][2]int64
	for at := int64(0); at < size; {
		start, err := unix.Seek(int(f.Fd()), at, unix.SEEK_HOLE)
		if err != nil {
			return nil
		}
		if start >= size {
			break
		}
		end, err := unix.Seek(int(f.Fd()), start, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) { // only a hole is left
			end = size
		} else if err != nil {
			return nil
		}
		if end <= start {
			return nil
		}
		holes = append(holes, [2]int64{start, end})
		at = end
	}
	return holes
}

var cryptexImages = []string{"os.dmg", "app.dmg"}

// allocateCryptexImages leaves Preboot's cryptex images (CURRENT of ROOT, which is at PATH) with no holes, after the last
// recipe that writes them. The boot grafts them, and the APFS graft cannot map a hole, although a hole reads as zeros: so
// contents and seal are unchanged. Zeros go over every hole, os.clone.dmg is cloned again from a filled os.dmg, and it
// refuses before writing when the volume has less free space than the holes, or when a hole is left. FREE below 0: the
// volume is asked. It returns the bytes filled, by name.
func (a *assembler) allocateCryptexImages(ctx context.Context, root *os.Root, current, at string, free int64) (*pyjson.Object, error) {
	open := func(name string, flag int) *os.File {
		info, err := root.Lstat(path.Join(current, name))
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		f, err := root.OpenFile(path.Join(current, name), flag, 0)
		if err != nil {
			return nil
		}
		return f
	}
	holes := map[string][][2]int64{}
	var need int64
	var names []string
	for _, name := range cryptexImages {
		if f := open(name, os.O_RDONLY); f != nil {
			holes[name] = holeMap(f)
			f.Close()
			names = append(names, name)
			for _, h := range holes[name] {
				need += h[1] - h[0]
			}
		}
	}
	reclone := false
	if f := open("os.clone.dmg", os.O_RDONLY); f != nil {
		reclone = len(holes["os.dmg"]) > 0 || len(holeMap(f)) > 0
		f.Close()
	}
	if need > 0 {
		if free < 0 {
			dir, err := root.Open(current)
			if err != nil {
				return nil, err
			}
			var fs unix.Statfs_t
			err = unix.Fstatfs(int(dir.Fd()), &fs)
			dir.Close()
			if err != nil {
				return nil, err
			}
			free = int64(fs.Bavail) * int64(fs.Bsize)
		}
		if free < need+1<<30 {
			return nil, fmt.Errorf("%s: the cryptex images have %d bytes of holes to fill (#90) and Preboot has %d bytes free; nothing was written", at, need, free)
		}
	}
	filled := pyjson.New()
	zero := make([]byte, 1<<20)
	for _, name := range names {
		var sum int64
		if len(holes[name]) > 0 {
			f := open(name, os.O_WRONLY)
			if f == nil {
				return nil, fmt.Errorf("%s/%s cannot be written", at, name)
			}
			for _, h := range holes[name] {
				for off := h[0]; off < h[1]; {
					if err := context.Cause(ctx); err != nil {
						f.Close()
						return nil, err
					}
					n, err := f.WriteAt(zero[:min(int64(len(zero)), h[1]-off)], off)
					if err != nil {
						f.Close()
						return nil, err
					}
					off += int64(n)
				}
				sum += h[1] - h[0]
			}
			if err := errors.Join(f.Sync(), f.Close()); err != nil {
				return nil, err
			}
		}
		filled.Set(name, sum)
	}
	if reclone {
		if err := root.Remove(path.Join(current, "os.clone.dmg")); err != nil {
			return nil, err
		}
		if err := a.cmd.run(ctx, "cp", "-c", filepath.Join(at, "os.dmg"), filepath.Join(at, "os.clone.dmg")); err != nil {
			return nil, err
		}
	}
	var left []string
	for _, name := range append(slices.Clone(cryptexImages), "os.clone.dmg") {
		if f := open(name, os.O_RDONLY); f != nil {
			if len(holeMap(f)) > 0 {
				left = append(left, name)
			}
			f.Close()
		}
	}
	if len(left) > 0 {
		slices.Sort(left)
		return nil, fmt.Errorf("%s: holes left in %s (#90)", at, strings.Join(left, ", "))
	}
	return filled, nil
}

// manifestsDir is where `hao verify` reads the installed files' manifests, on Data.
const manifestsDir = "private/var/db/hao/manifests"

var flagNames = []struct {
	bit  uint32
	name string
}{{0x1, "nodump"}, {0x2, "uchg"}, {0x8000, "hidden"}, {0x20000, "schg"}, {0x80000, "restricted"}, {0x100000, "sunlnk"}}

// manifestEntry is {sha256, mode, owner, flags} of REL in the first of ROOTS that has it as a regular file, or nil.
func manifestEntry(roots []*os.Root, rel string, count func(int64)) (*pyjson.Object, error) {
	for _, root := range roots {
		info, err := root.Lstat(rel)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		n, err := vol.At(root, rel)
		if err != nil {
			return nil, err
		}
		st, err := n.Lstat()
		n.Close()
		if err != nil {
			return nil, err
		}
		sum, err := hashFile(root, rel, count)
		if err != nil {
			return nil, err
		}
		flags := []string{}
		for _, f := range flagNames {
			if st.Flags&f.bit != 0 {
				flags = append(flags, f.name)
			}
		}
		slices.Sort(flags)
		return pyjson.New().Set("sha256", sum).Set("mode", fmt.Sprintf("%04o", st.Mode&0o7777)).
			Set("owner", fmt.Sprintf("%d:%d", st.Uid, st.Gid)).Set("flags", toList(flags)), nil
	}
	return nil, nil
}

// writeManifests writes one manifest per recipe of the files it declares, as they are installed now that the System is
// sealed: Data/private/var/db/hao/manifests/RECIPE.json, root:wheel 0644. A declared seed file (bytes macOS changes after
// the install) also carries "content": "seed" and its reason.
func writeManifests(declared []byte, system, data *os.Root, count func(int64)) (*pyjson.Object, error) {
	v, err := pyjson.Decode(declared)
	top, _ := v.(*pyjson.Object)
	if err != nil || top == nil {
		return nil, errors.New("the list of declared files cannot be read")
	}
	if err := data.MkdirAll(manifestsDir, 0o755); err != nil {
		return nil, err
	}
	own := func(name string, mode uint32) error {
		n, err := vol.At(data, name)
		if err != nil {
			return err
		}
		defer n.Close()
		if err := asRoot(func() error { return n.Chown(0, 0) }); err != nil {
			return err
		}
		return n.Chmod(mode)
	}
	counts := pyjson.New()
	for _, name := range slices.Sorted(slices.Values(top.Keys())) {
		entry := top.Obj(name)
		if name == "" || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
			return nil, fmt.Errorf("the declared recipe %q has no name a file can have", name)
		}
		files := pyjson.New()
		for _, f := range entry.List("files") {
			rel, _ := f.(string)
			found, err := manifestEntry([]*os.Root{system, data}, rel, count)
			if err != nil {
				return nil, err
			}
			if found == nil {
				continue
			}
			if seed := entry.Obj("seed"); seed != nil && seed.Has(rel) {
				found.Set("content", "seed").Set("reason", seed.Get(rel))
			}
			files.Set(rel, found)
		}
		target := path.Join(manifestsDir, name+".json")
		text := pyjson.Dumps(pyjson.New().Set("format", 1).Set("recipe", name).Set("pack", entry.Get("pack")).Set("files", files).Set("dirs", pyjson.New()), 1, true)
		if err := data.WriteFile(target, append(text, '\n'), 0o644); err != nil {
			return nil, err
		}
		if err := own(target, 0o644); err != nil {
			return nil, err
		}
		counts.Set(name, files.Len())
	}
	return counts, own(manifestsDir, 0o755)
}
