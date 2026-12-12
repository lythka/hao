// Package hardware is the base layers' two parts that came from OpenCore Legacy Patcher's Python: its legacy hardware
// overlay (row oclp_hardware) installed on an offline System and Data, as release/host-tools/oclp-hardware applies it, and
// the KDK's Intel kernel extensions, as OCLP's kdk_intel_payload.py prepares them.
package hardware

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
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
)

// Config is one application of the overlay.
type Config struct {
	Artifact     string   // the overlay: install-map.json, build.json and payload/
	System, Data *os.Root // the offline volumes, mounted; never the running system
	Report       string   // the record to make (hardware.json): it must not be there; "" makes none
	UID, GID     int      // whom the installed files belong to: 0 and 0 (root:wheel) in a build, the account in a test

	now func() time.Time // the record's "Time Patched"; a test gives its own
}

const (
	recordPath = "System/Library/CoreServices/OpenCore-Legacy-Patcher.plist"
	repairPath = "private/etc/rc.server"
)

// The preferences OCLP's non-Metal patches set; a Metal overlay takes them out again (sys_patch.py).
var nonMetalKeys = []string{"Moraea_DarkMenuBar", "Moraea_BlurBeta", "Moraea.EnableSpinHack", "Amy.MenuBar2Beta",
	"Moraea_RimBetaDisabled", "Moraea_ColorWidgetDisabled", "Moraea_BacklightHack", "ShowDate",
	"InternalDebugUseGPUProcessForCanvasRenderingEnabled", "WebKitExperimentalUseGPUProcessForCanvasRenderingEnabled",
	"WebKitPreferences.acceleratedDrawingEnabled", "NSEnableAppKitMenus", "NSZoomButtonShowMenu"}

// The operations of an old OCLP record whose kernel extensions are taken out of Data.
var recordOperations = []string{"Overwrite System Volume", "Overwrite Data Volume", "Merge System Volume", "Merge Data Volume"}

var darwinVersion = regexp.MustCompile(`Darwin Kernel Version (\d+)\.(\d+)\.(\d+)`)

// PlanApply validates the OCLP hardware overlay against read-only art, sys, and data roots,
// stages generated plists strictly into stageDir, and returns a HardwareApplyPlan for disk/image.
func PlanApply(art, sys, data *os.Root, stageDir string, now func() time.Time) (*producer.HardwareApplyPlan, error) {
	profile, err := readObject(art, "install-map.json")
	if err != nil {
		return nil, err
	}
	build, err := readObject(art, "build.json")
	if err != nil {
		return nil, err
	}
	entries, ok := profile.Get("entries").([]any)
	if !ok {
		return nil, errors.New("the hardware map has no list of entries")
	}
	id, err := identity(sys)
	if err != nil {
		return nil, err
	}
	want, _ := profile.Get("target_darwin_major").(json.Number)
	if f, err := want.Float64(); err != nil || f != float64(id.major) {
		return nil, fmt.Errorf("hardware map applies to Darwin %s", want)
	}
	plan := &producer.HardwareApplyPlan{
		DataRelocateDir: "Library/Relocated Extensions",
		RepairSrcRel:    "payload/RSRRepair",
		RepairDstRel:    repairPath,
		RecordStageRel:  path.Join("system", recordPath),
		RecordDstRel:    recordPath,
	}
	var removed []string
	prefs := pyjson.New()
	const plugins = "Library/Application Support/SkyLightPlugins"
	if exists(data, plugins) {
		plan.DataRemovals = append(plan.DataRemovals, plugins)
		removed = append(removed, plugins)
	}
	for _, p := range []struct {
		name    string
		keys    []string
		limited bool
	}{{"com.apple.CoreDisplay.plist", []string{"useMetal", "useIOP"}, true}, {".GlobalPreferences.plist", nonMetalKeys, false}} {
		rel := "Library/Preferences/" + p.name
		changed, out, err := planPreferenceEdit(data, rel, p.keys, p.limited)
		if err != nil {
			return nil, err
		}
		if len(changed) > 0 {
			dst := filepath.Join(stageDir, "data", filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(dst, out, 0o644); err != nil {
				return nil, err
			}
			plan.DataPrefWrites = append(plan.DataPrefWrites, rel)
			prefs.Set(p.name, changed)
		}
	}
	if exists(sys, recordPath) {
		kexts, err := recordKexts(sys)
		if err != nil {
			return nil, err
		}
		for _, rel := range kexts {
			if exists(data, rel) {
				plan.DataRemovals = append(plan.DataRemovals, rel)
				removed = append(removed, rel)
			}
		}
	}
	before := time.Date(2021, 10, 1, 0, 0, 0, 0, time.Local)
	for _, name := range kextNames(data) {
		from, to := "Library/Extensions/"+name, plan.DataRelocateDir+"/"+name
		st, err := data.Stat(from)
		if err != nil {
			return nil, err
		}
		if !st.ModTime().Before(before) {
			continue
		}
		plan.DataRenames = append(plan.DataRenames, producer.HardwareRename{From: from, To: to})
		removed = append(removed, from+" -> "+to)
	}
	clean := pyjson.New().Set("removed", removed).Set("preferences", prefs)

	var installed []string
	for i, e := range entries {
		o, _ := e.(*pyjson.Object)
		if o == nil || o.Str("destination") == "" || o.Str("support_package_relative_path") == "" {
			return nil, fmt.Errorf("the hardware map's entry %d is incomplete", i)
		}
		dest := o.Str("destination")
		parent := path.Dir(path.Clean(strings.TrimLeft(dest, "/")))
		if st, err := sys.Stat(parent); err != nil || !st.IsDir() {
			return nil, errors.New("hardware destination parent missing: " + path.Join(sys.Name(), parent))
		}
		plan.SystemOps = append(plan.SystemOps, producer.HardwareInstallOp{
			Operation: o.Str("operation"),
			SrcRel:    path.Join("payload", o.Str("support_package_relative_path")),
			ParentRel: parent,
			Dest:      dest,
		})
		installed = append(installed, dest)
	}
	sn, err := nodeAt(art, "payload/RSRRepair")
	if err != nil {
		return nil, err
	}
	r, err := sn.OpenFile()
	sn.Close()
	if err != nil {
		return nil, err
	}
	repairSum, _, err := work.Hash(context.Background(), r, nil)
	r.Close()
	if err != nil {
		return nil, err
	}
	recBody, err := buildRecordPlist(profile, build, id, now)
	if err != nil {
		return nil, err
	}
	recStage := filepath.Join(stageDir, filepath.FromSlash(plan.RecordStageRel))
	if err := os.MkdirAll(filepath.Dir(recStage), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(recStage, recBody, 0o644); err != nil {
		return nil, err
	}
	plan.Body = append(pyjson.Dumps(pyjson.New().Set("operation", "apply-oclp-hardware").Set("actual_target", id.json()).
		Set("donor_policy", profile.Get("donor_policy")).Set("installed", installed).Set("cleanup", clean).
		Set("rsrrepair_sha256", repairSum).
		Set("finalization", "REQUIRED: declared donor KDK, final Boot/System KC, Preboot and snapshot stages"), 2, false), '\n')
	return plan, nil
}

func planPreferenceEdit(data *os.Root, name string, keys []string, limited bool) ([]string, []byte, error) {
	if !exists(data, name) {
		return nil, nil, nil
	}
	raw, err := data.ReadFile(name)
	if err != nil {
		return nil, nil, err
	}
	v, _, err := coreplist.ReadPlist(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("Data's %s: %w", name, err)
	}
	d, _ := v.(*coreplist.PlistDict)
	if d == nil {
		return nil, nil, nil
	}
	var changed []string
	for _, k := range keys {
		if x, ok := d.Get(k); ok && (!limited || yesNo(x)) {
			changed = append(changed, k)
		}
	}
	if len(changed) == 0 {
		return nil, nil, nil
	}
	for _, k := range changed {
		i := slices.Index(d.Keys, k)
		d.Keys, d.Values = slices.Delete(d.Keys, i, i+1), slices.Delete(d.Values, i, i+1)
	}
	out, err := coreplist.WritePlist(d, bytes.HasPrefix(raw, []byte("bplist")))
	return changed, out, err
}

// Apply installs the overlay's files on c.System in the map's order, takes out what an older OCLP left on c.Data, puts
// OCLP's RSRRepair at Data's private/etc/rc.server, writes OCLP's record of the patch sets, and then the report, whose
// bytes it returns. The order and the refusals are OCLP's: a refusal after the first change leaves what came before it.
func Apply(ctx context.Context, rep *work.Report, c Config) ([]byte, error) {
	for _, r := range []*os.Root{c.System, c.Data} {
		top, err := os.Stat("/")
		if err != nil {
			return nil, err
		}
		if st, err := r.Stat("."); err != nil || os.SameFile(st, top) {
			return nil, errors.Join(errors.New("offline System/Data roots are required; refusing the booted root"), err)
		}
	}
	art, err := os.OpenRoot(c.Artifact)
	if err != nil {
		return nil, err
	}
	defer art.Close()
	profile, err := readObject(art, "install-map.json")
	if err != nil {
		return nil, err
	}
	build, err := readObject(art, "build.json")
	if err != nil {
		return nil, err
	}
	entries, ok := profile.Get("entries").([]any)
	if !ok {
		return nil, errors.New("the hardware map has no list of entries")
	}
	id, err := identity(c.System)
	if err != nil {
		return nil, err
	}
	want, _ := profile.Get("target_darwin_major").(json.Number)
	if f, err := want.Float64(); err != nil || f != float64(id.major) {
		return nil, fmt.Errorf("hardware map applies to Darwin %s", want)
	}
	clean, err := cleanup(c.System, c.Data)
	if err != nil {
		return nil, err
	}
	in := &installer{ctx: ctx, art: art, sys: c.System, uid: c.UID, gid: c.GID}
	if rep != nil {
		in.count = rep.Add
	}
	var installed []string
	for i, e := range entries {
		o, _ := e.(*pyjson.Object)
		if o == nil || o.Str("destination") == "" || o.Str("support_package_relative_path") == "" {
			return nil, fmt.Errorf("the hardware map's entry %d is incomplete", i)
		}
		dest := o.Str("destination")
		parent := path.Dir(path.Clean(strings.TrimLeft(dest, "/")))
		// Unlike OCLP's silent skip, a missing Golden Gate parent is an unapplied map entry.
		if st, err := c.System.Stat(parent); err != nil || !st.IsDir() {
			return nil, errors.New("hardware destination parent missing: " + path.Join(c.System.Name(), parent))
		}
		if rep != nil {
			rep.Item(dest)
		}
		if err := in.entry(o.Str("operation"), path.Join("payload", o.Str("support_package_relative_path")), parent); err != nil {
			return nil, err
		}
		installed = append(installed, dest)
	}
	repair, err := in.repair(c.Data)
	if err != nil {
		return nil, err
	}
	if err := in.record(profile, build, id, c.now); err != nil {
		return nil, err
	}
	body := append(pyjson.Dumps(pyjson.New().Set("operation", "apply-oclp-hardware").Set("actual_target", id.json()).
		Set("donor_policy", profile.Get("donor_policy")).Set("installed", installed).Set("cleanup", clean).
		Set("rsrrepair_sha256", repair).
		Set("finalization", "REQUIRED: declared donor KDK, final Boot/System KC, Preboot and snapshot stages"), 2, false), '\n')
	if c.Report != "" {
		f, err := os.OpenFile(c.Report, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(body)
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
	}
	return body, nil
}

func readObject(r *os.Root, name string) (*pyjson.Object, error) {
	data, err := r.ReadFile(name)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	o, _ := v.(*pyjson.Object)
	if err == nil && o == nil {
		err = errors.New("not a JSON object")
	}
	if err != nil {
		return nil, fmt.Errorf("the overlay's %s: %w", name, err)
	}
	return o, nil
}

// target is what the overlay goes on, from the System itself.
type target struct {
	version, build string
	major, minor   int
	kernel         string // sha256
}

func (t target) json() *pyjson.Object {
	return pyjson.New().Set("product_version", t.version).Set("product_build", t.build).Set("darwin_major", t.major).
		Set("darwin_minor", t.minor).Set("kernel_sha256", t.kernel)
}

// identity is the System's version and build, and its kernel's Darwin version and sha256.
func identity(sys *os.Root) (target, error) {
	var t target
	data, err := sys.ReadFile("System/Library/CoreServices/SystemVersion.plist")
	if err != nil {
		return t, err
	}
	v, _, err := coreplist.ReadPlist(data)
	d, _ := v.(*coreplist.PlistDict)
	if err != nil || d == nil {
		return t, errors.Join(errors.New("the target's SystemVersion.plist is no dictionary"), err)
	}
	version, _ := d.Get("ProductVersion")
	build, _ := d.Get("ProductBuildVersion")
	var ok1, ok2 bool
	if t.version, ok1 = version.(string); !ok1 {
		return t, errors.New("the target's SystemVersion.plist has no ProductVersion")
	}
	if t.build, ok2 = build.(string); !ok2 {
		return t, errors.New("the target's SystemVersion.plist has no ProductBuildVersion")
	}
	kernel, err := sys.ReadFile("System/Library/Kernels/kernel")
	if err != nil {
		return t, err
	}
	m := darwinVersion.FindSubmatch(kernel)
	if m == nil {
		return t, errors.New("target kernel has no Darwin identity")
	}
	var err1, err2 error
	t.major, err1 = strconv.Atoi(string(m[1]))
	t.minor, err2 = strconv.Atoi(string(m[2]))
	t.kernel = work.SHA256(kernel)
	return t, errors.Join(err1, err2)
}

// exists is pathlib's exists: the name, its links followed, is there.
func exists(r *os.Root, name string) bool {
	_, err := r.Stat(name)
	return err == nil
}

// remove takes out NAME: a file or link itself, a folder with what it holds; nothing there is no error.
func remove(r *os.Root, name string) error {
	st, err := r.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case st.Mode().IsRegular() || st.Mode()&fs.ModeSymlink != 0:
		return r.Remove(name)
	}
	return r.RemoveAll(name)
}

// cleanup takes out what an older OCLP left on Data (sys_patch.py, kernel_collection/support.py): SkyLight plug-ins, the
// non-Metal preferences, the kernel extensions its record lists, and Data's kernel extensions from before October 2021,
// which go to Library/Relocated Extensions.
func cleanup(sys, data *os.Root) (*pyjson.Object, error) {
	var removed []string
	prefs := pyjson.New()
	const plugins = "Library/Application Support/SkyLightPlugins"
	if exists(data, plugins) {
		if err := remove(data, plugins); err != nil {
			return nil, err
		}
		removed = append(removed, plugins)
	}
	for _, p := range []struct {
		name    string
		keys    []string
		limited bool
	}{{"com.apple.CoreDisplay.plist", []string{"useMetal", "useIOP"}, true}, {".GlobalPreferences.plist", nonMetalKeys, false}} {
		changed, err := editPreferences(data, "Library/Preferences/"+p.name, p.keys, p.limited)
		if err != nil {
			return nil, err
		}
		if len(changed) > 0 {
			prefs.Set(p.name, changed)
		}
	}
	if exists(sys, recordPath) {
		kexts, err := recordKexts(sys)
		if err != nil {
			return nil, err
		}
		for _, rel := range kexts {
			if exists(data, rel) {
				if err := remove(data, rel); err != nil {
					return nil, err
				}
				removed = append(removed, rel)
			}
		}
	}
	const relocated = "Library/Relocated Extensions"
	if err := data.MkdirAll(relocated, 0o755); err != nil {
		return nil, err
	}
	before := time.Date(2021, 10, 1, 0, 0, 0, 0, time.Local)
	for _, name := range kextNames(data) {
		from, to := "Library/Extensions/"+name, relocated+"/"+name
		st, err := data.Stat(from)
		if err != nil {
			return nil, err
		}
		if !st.ModTime().Before(before) {
			continue
		}
		if err := remove(data, to); err != nil {
			return nil, err
		}
		if err := data.Rename(from, to); err != nil {
			return nil, err
		}
		removed = append(removed, from+" -> "+to)
	}
	return pyjson.New().Set("removed", removed).Set("preferences", prefs), nil
}

// kextNames are the names in Data's Library/Extensions that end in .kext, in the folder's own order (pathlib's glob).
func kextNames(data *os.Root) []string {
	f, err := data.Open("Library/Extensions")
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, _ := f.ReadDir(-1)
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".kext") {
			names = append(names, e.Name())
		}
	}
	return names
}

// editPreferences takes KEYS out of the property list NAME, in place and in its own form; LIMITED takes only those whose
// value is a yes or no. It says which it took.
func editPreferences(data *os.Root, name string, keys []string, limited bool) ([]string, error) {
	if !exists(data, name) {
		return nil, nil
	}
	raw, err := data.ReadFile(name)
	if err != nil {
		return nil, err
	}
	v, _, err := coreplist.ReadPlist(raw)
	if err != nil {
		return nil, fmt.Errorf("Data's %s: %w", name, err)
	}
	d, _ := v.(*coreplist.PlistDict)
	if d == nil {
		return nil, nil
	}
	var changed []string
	for _, k := range keys {
		if x, ok := d.Get(k); ok && (!limited || yesNo(x)) {
			changed = append(changed, k)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	for _, k := range changed {
		i := slices.Index(d.Keys, k)
		d.Keys, d.Values = slices.Delete(d.Keys, i, i+1), slices.Delete(d.Values, i, i+1)
	}
	out, err := coreplist.WritePlist(d, bytes.HasPrefix(raw, []byte("bplist")))
	if err != nil {
		return nil, err
	}
	f, err := data.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(out)
	return changed, errors.Join(err, f.Close())
}

// yesNo is Python's `value in (False, True, '0', '1', 'false', 'true')`, where 0 and 1 are False and True.
func yesNo(v any) bool {
	switch v := v.(type) {
	case bool:
		return true
	case string:
		return v == "0" || v == "1" || v == "false" || v == "true"
	case int64:
		return v == 0 || v == 1
	case uint64:
		return v == 0 || v == 1
	case float64:
		return v == 0 || v == 1
	}
	return false
}

// recordKexts are the kernel extensions an old OCLP record lists in a folder named ...Extensions, as Data paths.
func recordKexts(sys *os.Root) ([]string, error) {
	data, err := sys.ReadFile(recordPath)
	if err != nil {
		return nil, err
	}
	v, _, err := coreplist.ReadPlist(data)
	top, _ := v.(*coreplist.PlistDict)
	if err != nil || top == nil {
		return nil, errors.Join(errors.New("the System's old OCLP record is no dictionary"), err)
	}
	var out []string
	for _, p := range top.Values {
		set, _ := p.(*coreplist.PlistDict)
		if set == nil {
			continue
		}
		for _, op := range recordOperations {
			x, ok := set.Get(op)
			if !ok {
				continue
			}
			folders, _ := x.(*coreplist.PlistDict)
			if folders == nil {
				return nil, fmt.Errorf("the System's old OCLP record has a %q that is no dictionary", op)
			}
			for i, folder := range folders.Keys {
				if !strings.HasSuffix(folder, "Extensions") {
					continue
				}
				var names []any
				switch e := folders.Values[i].(type) {
				case *coreplist.PlistDict:
					names = make([]any, len(e.Keys))
					for i, k := range e.Keys {
						names[i] = k
					}
				case *coreplist.PlistArray:
					names = e.Items
				case string: // Python iterates its letters: none ends in .kext
				default:
					return nil, fmt.Errorf("the System's old OCLP record lists %q in a form OCLP does not write", folder)
				}
				for _, n := range names {
					name, ok := n.(string)
					if !ok {
						return nil, fmt.Errorf("the System's old OCLP record lists a name in %q that is no text", folder)
					}
					if !strings.HasSuffix(name, ".kext") {
						continue
					}
					// Python would join an absolute name or one with .. outside Data, and delete it there
					if !fs.ValidPath(path.Clean(name)) || slices.Contains(strings.Split(name, "/"), "..") || strings.HasPrefix(name, "/") {
						return nil, fmt.Errorf("the System's old OCLP record names %q, which is not inside Data's Library/Extensions", name)
					}
					out = append(out, path.Join("Library/Extensions", name))
				}
			}
		}
	}
	return out, nil
}

// installer puts the overlay's files on the System as OCLP's sys_patch/utilities/files.py does.
type installer struct {
	ctx      context.Context
	art, sys *os.Root
	uid, gid int
	count    func(int64)
}

// entry installs SRC, a path of the artifact, under the System folder PARENT with SRC's name. A merge is rsync -a and then
// mode 0755 and the owner on what came from SRC; anything else replaces what is there with a copy as cp -R makes it
// (a new time, the attributes, no flags), every part of it mode 0755 and the owner's.
func (in *installer) entry(op, src, parent string) error {
	dst := path.Join(parent, path.Base(src))
	if op == "Merge System Volume" || op == "Merge Data Volume" {
		return in.sync(src, dst, true)
	}
	st, err := in.art.Stat(src)
	tree := err == nil && st.IsDir()
	if exists(in.sys, dst) {
		if !tree {
			if l, err := in.sys.Lstat(dst); err == nil && l.IsDir() {
				return fmt.Errorf("rm: %s: is a directory", dst)
			}
			err = in.sys.Remove(dst)
		} else {
			err = in.sys.RemoveAll(dst)
		}
		if err != nil {
			return err
		}
	}
	if !tree {
		return in.copyFile(src, dst)
	}
	return in.copyTree(src, dst)
}

// own gives NAME (not followed when it is a link) mode 0755 and the owner.
func (in *installer) own(name string, link bool) error {
	if link {
		n, err := nodeAt(in.sys, name)
		if err != nil {
			return err
		}
		defer n.Close()
		return errors.Join(n.Chmod(0o755), n.Chown(in.uid, in.gid))
	}
	return errors.Join(in.sys.Chmod(name, 0o755), in.sys.Chown(name, in.uid, in.gid))
}

// copyFile is cp SRC (its links followed) to the new file DST, with SRC's extended attributes.
func (in *installer) copyFile(src, dst string) error {
	r, err := in.art.Open(src)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("Source file not found: " + src)
	} else if err != nil {
		return err
	}
	defer r.Close()
	if st, err := r.Stat(); err != nil || !st.Mode().IsRegular() {
		return errors.Join(fmt.Errorf("%s is not a file", src), err)
	}
	if _, err := in.write(r, dst, func(w *os.File) error { return copyXattrs(r, w) }); err != nil {
		return err
	}
	return in.own(dst, false)
}

// write copies R to the new file DST, then calls FINISH with it open. A failed copy leaves no DST.
func (in *installer) write(r *os.File, dst string, finish func(*os.File) error) (string, error) {
	w, err := in.sys.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	sum, _, err := work.CopyHash(in.ctx, w, r, in.count)
	if err == nil {
		err = finish(w)
	}
	if err = errors.Join(err, w.Close()); err != nil {
		return "", errors.Join(err, in.sys.Remove(dst))
	}
	return sum, nil
}

// copyXattrs gives W the extended attributes R has, as cp and ditto copy them.
func copyXattrs(r, w *os.File) error {
	xs, err := fdXattrs(int(r.Fd()))
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(xs)) {
		if err := unix.Fsetxattr(int(w.Fd()), name, xs[name], 0); err != nil {
			return fmt.Errorf("extended attribute %s: %w", name, err)
		}
	}
	return nil
}

// copyTree is cp -R SRC DST (links copied as links), then chmod -R 755 and chown -R.
func (in *installer) copyTree(src, dst string) error {
	st, err := in.art.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		target, err := in.art.Readlink(src)
		if err != nil {
			return err
		}
		if err := in.sys.Symlink(target, dst); err != nil {
			return err
		}
		return in.own(dst, true)
	case st.Mode().IsRegular():
		return in.copyFile(src, dst)
	case !st.IsDir():
		return fmt.Errorf("%s is not a file, folder or link", src)
	}
	if err := in.sys.Mkdir(dst, 0o700); err != nil {
		return err
	}
	if err := in.dirXattrs(src, dst); err != nil {
		return err
	}
	entries, err := in.list(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := in.copyTree(path.Join(src, e.Name()), path.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return in.own(dst, false)
}

func (in *installer) list(dir string) ([]fs.DirEntry, error) {
	f, err := in.art.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (in *installer) dirXattrs(src, dst string) error {
	r, err := in.art.Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := in.sys.Open(dst)
	if err != nil {
		return err
	}
	defer w.Close()
	return copyXattrs(r, w)
}

// sync makes DST what SRC is, as rsync -a makes it: a file whose size and modification second are the same is left as
// it is, any other file is written new and put in its place; times are kept to the second; no attributes or flags are
// copied. Then every folder and file that came from SRC gets mode 0755 and the owner (fix_permissions), except a file
// left as it was that has other names too: under a merge (not at TOP), its mode and owner would change everywhere.
func (in *installer) sync(src, dst string, top bool) error {
	if err := context.Cause(in.ctx); err != nil {
		return err
	}
	sn, err := nodeAt(in.art, src)
	if err != nil {
		return fmt.Errorf("rsync: %s: %w", src, err)
	}
	defer sn.Close()
	st, err := sn.Lstat()
	if err != nil {
		return fmt.Errorf("rsync: %s: %w", src, err)
	}
	dn, err := nodeAt(in.sys, dst)
	if err != nil {
		return err
	}
	defer dn.Close()
	old, err := dn.Lstat()
	there := err == nil
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	kind, oldKind := st.Mode&unix.S_IFMT, old.Mode&unix.S_IFMT
	mtime := time.Unix(st.Mtim.Sec, 0)
	switch kind {
	case unix.S_IFDIR:
		if there && oldKind != unix.S_IFDIR {
			if err := in.sys.Remove(dst); err != nil {
				return err
			}
			there = false
		}
		if !there {
			if err := in.sys.Mkdir(dst, 0o700); err != nil {
				return err
			}
		}
		entries, err := in.list(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := in.sync(path.Join(src, e.Name()), path.Join(dst, e.Name()), false); err != nil {
				return err
			}
		}
		return errors.Join(in.own(dst, false), in.sys.Chtimes(dst, mtime, mtime))
	case unix.S_IFLNK:
		target, err := in.art.Readlink(src)
		if err != nil {
			return err
		}
		if was, _ := in.sys.Readlink(dst); !there || oldKind != unix.S_IFLNK || was != target {
			if there {
				if err := in.sys.Remove(dst); err != nil {
					return err
				}
			}
			if err := in.sys.Symlink(target, dst); err != nil {
				return err
			}
		}
		at := []unix.Timespec{{Sec: st.Mtim.Sec}, {Sec: st.Mtim.Sec}}
		return errors.Join(dn.Chmod(uint32(st.Mode)), dn.Chown(in.uid, in.gid),
			unix.UtimesNanoAt(dn.Fd(), dn.Leaf, at, unix.AT_SYMLINK_NOFOLLOW))
	case unix.S_IFREG:
	default:
		return fmt.Errorf("%s is not a file, folder or link", src)
	}
	if there && oldKind == unix.S_IFREG && old.Size == st.Size && old.Mtim.Sec == st.Mtim.Sec {
		if !top && old.Nlink > 1 {
			return nil
		}
		return in.own(dst, false)
	}
	if there && oldKind == unix.S_IFDIR {
		return fmt.Errorf("rsync: cannot put a file in place of the folder %s", dst)
	}
	r, err := in.art.Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := ""
	for i := 0; tmp == ""; i++ {
		tmp = path.Join(path.Dir(dst), "."+path.Base(dst)+".hao"+strconv.Itoa(i))
		if _, err := in.sys.Lstat(tmp); err == nil {
			tmp = ""
		}
	}
	if _, err := in.write(r, tmp, func(*os.File) error { return nil }); err != nil {
		return err
	}
	err = errors.Join(in.own(tmp, false), in.sys.Chtimes(tmp, mtime, mtime))
	if err == nil {
		err = in.sys.Rename(tmp, dst)
	}
	if err != nil {
		return errors.Join(err, in.sys.Remove(tmp))
	}
	return nil
}

// repair puts OCLP's RSRRepair at Data's private/etc/rc.server as ditto copies it (times, attributes and flags kept),
// mode 0755 and the owner's, and gives its sha256.
func (in *installer) repair(data *os.Root) (string, error) {
	if err := data.MkdirAll(path.Dir(repairPath), 0o755); err != nil {
		return "", err
	}
	sn, err := nodeAt(in.art, "payload/RSRRepair")
	if err != nil {
		return "", err
	}
	defer sn.Close()
	r, err := sn.OpenFile()
	if err != nil {
		return "", err
	}
	defer r.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(r.Fd()), &st); err != nil {
		return "", err
	}
	if l, err := data.Lstat(repairPath); err == nil {
		if l.IsDir() {
			return "", errors.New("Data's " + repairPath + " is a folder")
		}
		if err := data.Remove(repairPath); err != nil {
			return "", err
		}
	}
	dataIn := *in
	dataIn.sys = data
	sum, err := dataIn.write(r, repairPath, func(w *os.File) error { return copyXattrs(r, w) })
	if err != nil {
		return "", err
	}
	n, err := nodeAt(data, repairPath)
	if err != nil {
		return "", err
	}
	defer n.Close()
	if err := n.SetTimes(st, path.Join(data.Name(), repairPath)); err != nil {
		return "", err
	}
	if flags := st.Flags &^ flagUFCompressed; flags != 0 {
		if err := n.Chflags(flags); err != nil {
			return "", err
		}
	}
	return sum, dataIn.own(repairPath, false)
}

func buildRecordPlist(profile, build *pyjson.Object, id target, now func() time.Time) ([]byte, error) {
	if now == nil {
		now = time.Now
	}
	t := now()
	patched := t.Format("2006-01-02T15:04:05") // datetime.now().isoformat(): microseconds when there are any
	if us := t.Nanosecond() / 1000; us != 0 {
		patched += fmt.Sprintf(".%06d", us)
	}
	oclp, _ := profile.Get("oclp_version").(string)
	psp, _ := profile.Get("psp_version").(string)
	if oclp == "" || psp == "" {
		return nil, errors.New("the hardware map names no OCLP or PatcherSupportPkg version")
	}
	d := &coreplist.PlistDict{}
	for _, kv := range []struct {
		k string
		v any
	}{
		{"OpenCore Legacy Patcher", "v" + oclp}, {"PatcherSupportPkg", "v" + psp}, {"Time Patched", patched},
		{"OCLP Source Commit", profile.Get("source_commit")},
		{"OS Version", fmt.Sprintf("%d.%d (%s)", id.major, id.minor, id.build)},
		{"Hardware Donor Policy", profile.Get("donor_policy")}, {"Custom Signature", build.Get("psp_custom_signature")},
		{"Kernel Debug Kit Used", "Explicit external donor stage; see image build record"},
		{"Metal Library Used", "Explicit static PSP hardware map"},
	} {
		v, err := plistOf(kv.v)
		if err != nil {
			return nil, fmt.Errorf("OCLP's record, %s: %w", kv.k, err)
		}
		d.Set(kv.k, v)
	}
	patches := profile.Obj("patches")
	if patches == nil {
		return nil, errors.New("the hardware map has no patch sets")
	}
	for k, v := range patches.All() {
		p, err := plistOf(v)
		if err != nil {
			return nil, fmt.Errorf("OCLP's record, %s: %w", k, err)
		}
		d.Set(k, p)
	}
	return coreplist.WritePlist(d, false)
}

// record writes OCLP's record of what it installed, which OCLP's own app reads: its versions, the time, the target and
// the patch sets with their files.
func (in *installer) record(profile, build *pyjson.Object, id target, now func() time.Time) error {
	body, err := buildRecordPlist(profile, build, id, now)
	if err != nil {
		return err
	}
	f, err := in.sys.OpenFile(recordPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return errors.Join(in.sys.Chmod(recordPath, 0o644), in.sys.Chown(recordPath, in.uid, in.gid))
}

// plistOf is a JSON value of the overlay as plistlib writes it.
func plistOf(v any) (any, error) {
	switch v := v.(type) {
	case string, bool:
		return v, nil
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, nil
		}
		return v.Float64()
	case []any:
		a := &coreplist.PlistArray{}
		for _, x := range v {
			p, err := plistOf(x)
			if err != nil {
				return nil, err
			}
			a.Items = append(a.Items, p)
		}
		return a, nil
	case *pyjson.Object:
		d := &coreplist.PlistDict{}
		for k, x := range v.All() {
			p, err := plistOf(x)
			if err != nil {
				return nil, err
			}
			d.Set(k, p)
		}
		return d, nil
	}
	return nil, fmt.Errorf("%v cannot be in a property list", v)
}
