package cryptex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
	"golang.org/x/sys/unix"
)

// The fold (golden-gate-shared-cache's fold.py): the OS cryptex's x86_64 cache becomes a rebuilt family that holds the
// System's on-disk providers as cache images, and those files leave the System, so dyld loads nothing at a cache
// install path from the disk.

const (
	sidecar    = "hao-cache-provider" // beside the cache; the family's guest metadata, not a cache file
	foldRecord = "System/Library/CoreServices/golden-gate-shared-cache.json"
	foldWork   = ".golden-gate-shared-cache-os.dmg"
)

func refuse(format string, a ...any) error {
	return &cachefix.Refused{Text: "golden-gate-shared-cache: " + fmt.Sprintf(format, a...)}
}

// reviewed is providers.txt: the install paths, without the leading slash, of the R, C and N lines.
type reviewed struct{ required, companions, notLoaded []string }

func readReviewed(path string) (*reviewed, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r := &reviewed{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			return nil, fmt.Errorf("%s: a line names no path: %q", path, line)
		}
		rel := strings.TrimLeft(strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(line, " \t"), f[0])), "/")
		switch f[0] {
		case "R":
			r.required = append(r.required, rel)
		case "C":
			r.companions = append(r.companions, rel)
		case "N":
			r.notLoaded = append(r.notLoaded, rel)
		default:
			return nil, fmt.Errorf("%s: a line of kind %q", path, f[0])
		}
	}
	sort.Strings(r.notLoaded)
	return r, nil
}

// artifact is what the fold reads of a rebuilt family: its cache files, the roots it retires, the bytes of each
// provider, and the cache it was made from.
type artifact struct {
	dir       string
	files     []string
	roots     []string
	providers map[string]string
	inputs    map[string]string
	revision  any
	commit    any
	dirty     any
}

// cacheFiles are the x86_64 family's files in DIR (main, subcaches, .map, .atlas) by name, links left out.
func cacheFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), cachefix.Stem) && e.Type()&os.ModeSymlink == 0 {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func text(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return "None"
	}
	return strings.Trim(string(pyjson.Dumps(v, -1, false)), `"`)
}

func loadArtifact(dir string) (*artifact, error) {
	build, err := readObject(filepath.Join(dir, "build.json"))
	if err != nil {
		return nil, err
	}
	if !build.Has("system") {
		return nil, refuse("build.json names no system")
	}
	system := strings.TrimRight(text(build.Get("system")), "/") + "/"
	a := &artifact{dir: dir, providers: map[string]string{}, inputs: map[string]string{},
		revision: build.Get("revision"), commit: build.Get("git_commit"), dirty: build.Get("git_dirty")}
	roots, err := os.ReadFile(filepath.Join(dir, "retired-roots.txt"))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(roots)) {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") {
			a.roots = append(a.roots, strings.TrimLeft(strings.TrimSpace(line), "/"))
		}
	}
	provenance, err := readObject(filepath.Join(dir, "provider-provenance.json"))
	if err != nil {
		return nil, err
	}
	sources := provenance.Obj("provider_sources")
	if schema, ok := provenance.Int("schema"); !ok || schema != 1 || sources == nil {
		return nil, refuse("provider-provenance.json is not schema 1 with provider_sources")
	}
	for _, name := range sources.Keys() {
		entry := sources.Obj(name)
		if entry == nil {
			return nil, refuse("provider %s: its record is no object", name)
		}
		origin, _ := entry.Get("origin").(string)
		if origin == "system" && !strings.HasPrefix(text(entry.Get("path")), system) {
			return nil, refuse("provider %s: %s is not under the artifact system %s", name, text(entry.Get("path")), system)
		}
		if origin != "system" && origin != "file" {
			return nil, refuse("provider %s: unknown origin %s", name, pyRepr(entry.Get("origin")))
		}
		root, sum := strings.TrimLeft(text(entry.Get("install_path")), "/"), entry.Str("sha256")
		if have, ok := a.providers[root]; ok && have != sum {
			return nil, refuse("provider-provenance.json names /%s twice with different bytes", root)
		} else if !ok {
			a.providers[root] = sum
		}
	}
	for _, v := range build.List("inputs") {
		entry, _ := v.(*pyjson.Object)
		if entry == nil {
			continue
		}
		path := entry.Str("path")
		name, parent := filepath.Base(path), filepath.Dir(path)
		if strings.HasPrefix(name, cachefix.Stem) && strings.HasSuffix(parent, "/"+dyldDir) && !strings.Contains(path, "/DriverKit/") {
			sum := entry.Str("sha256")
			if have, ok := a.inputs[name]; ok && have != sum {
				return nil, refuse("build.json names two input caches for %s", name)
			} else if !ok {
				a.inputs[name] = sum
			}
		}
	}
	if a.files, err = cacheFiles(dir); err != nil {
		return nil, err
	}
	if !slices.Contains(a.files, cachefix.Stem) {
		return nil, refuse("%s has no %s", dir, cachefix.Stem)
	}
	if _, ok := a.inputs[cachefix.Stem]; !ok {
		return nil, refuse("build.json does not record the input cache family (inputs: .../System/Library/dyld/%s* with sha256)", cachefix.Stem)
	}
	return a, nil
}

func pyRepr(v any) string {
	switch t := v.(type) {
	case string:
		return "'" + t + "'"
	case nil:
		return "None"
	}
	return string(pyjson.Dumps(v, -1, false))
}

func pyStrings(v []string) string {
	if len(v) == 0 {
		return "none"
	}
	q := make([]string, len(v))
	for i, s := range v {
		q[i] = "'" + s + "'"
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// checkRoots: the artifact's roots are the reviewed providers, all required ones, nothing unreviewed, none twice.
func checkRoots(roots []string, r *reviewed) error {
	found := slices.Compact(slices.Sorted(slices.Values(roots)))
	if len(found) != len(roots) {
		return refuse("retired-roots.txt lists a root twice")
	}
	var unreviewed, missing []string
	for _, root := range found {
		if !slices.Contains(r.required, root) && !slices.Contains(r.companions, root) {
			unreviewed = append(unreviewed, root)
		}
	}
	for _, root := range slices.Compact(slices.Sorted(slices.Values(r.required))) {
		if !slices.Contains(found, root) {
			missing = append(missing, root)
		}
	}
	if len(unreviewed)+len(missing) > 0 {
		return refuse("retired roots differ from src/providers.txt (not reviewed: %s; required but not folded in: %s)", pyStrings(unreviewed), pyStrings(missing))
	}
	return nil
}

// checkProviders: every root is a file of the System with the bytes the artifact folded in.
func checkProviders(ctx context.Context, system string, a *artifact) (*pyjson.Object, error) {
	var problems []string
	found := pyjson.New()
	for _, root := range a.roots {
		want, ok := a.providers[root]
		path := filepath.Join(system, root)
		switch {
		case !ok:
			problems = append(problems, root+": no provider-provenance record")
		case !regular(path):
			problems = append(problems, root+": not a file on this System")
		default:
			have, err := fileSHA256(ctx, path)
			if err != nil {
				return nil, err
			}
			if have != want {
				problems = append(problems, fmt.Sprintf("%s: %s on this System, the cache holds %s", root, have[:12], want[:min(12, len(want))]))
			} else {
				found.Set(root, want)
			}
		}
	}
	if len(problems) > 0 {
		return nil, refuse("%d provider(s) differ from the artifact (rebuild it from this image): %s", len(problems), strings.Join(problems, "; "))
	}
	return found, nil
}

// unedited is the sha256 of the cache file PATH with EDITS taken back out and the file signed again, from a copy in
// WORKSPACE; ok false when PATH does not carry the edits.
func unedited(ctx context.Context, path string, edits []cachefix.Edit, workspace string) (sum string, ok bool, err error) {
	copyPath := filepath.Join(workspace, ".unedited-"+filepath.Base(path))
	if err := copyPlain(ctx, nil, path, copyPath); err != nil {
		return "", false, errors.Join(err, removeFile(copyPath))
	}
	defer func() { err = errors.Join(err, removeFile(copyPath)) }()
	f, err := os.OpenFile(copyPath, os.O_RDWR, 0)
	if err != nil {
		return "", false, err
	}
	for _, e := range edits {
		got := make([]byte, len(e.After))
		if _, err := f.ReadAt(got, e.Offset); err != nil || string(got) != string(e.After) {
			f.Close()
			return "", false, nil
		}
		if _, err := f.WriteAt(e.Before, e.Offset); err != nil {
			f.Close()
			return "", false, err
		}
	}
	if err := f.Close(); err != nil {
		return "", false, err
	}
	if _, err := cachefix.Resign(copyPath, true); err != nil {
		return "", false, err
	}
	sum, err = fileSHA256(ctx, copyPath)
	return sum, err == nil, err
}

// laterEdits are golden-gate-userspace's edit groups a family may predate, by group and file: the prespecialization
// edits, from that recipe's data, for the files DYLD has; and the model gates, planned on the artifact's family
// (none when it does not list this Mac once per image).
func (r *Rebuild) laterEdits(dyld string, a *artifact) (map[string]map[string][]cachefix.Edit, error) {
	var data cachefix.Prespecialization
	if err := readJSON(filepath.Join(r.userspace(), "prespecialization-26B131.json"), &data); err != nil {
		return nil, err
	}
	all, err := data.Edits()
	if err != nil {
		return nil, err
	}
	for name := range all {
		if st, err := os.Stat(filepath.Join(dyld, name)); err != nil || !st.Mode().IsRegular() {
			delete(all, name)
		}
	}
	return map[string]map[string][]cachefix.Edit{"prespecialization": all, "model-gates": r.modelGates(a.dir)}, nil
}

// modelGates are the model-gate edits of the family in DIR by file; none when they cannot be planned there.
func (r *Rebuild) modelGates(dir string) map[string][]cachefix.Edit {
	out := map[string][]cachefix.Edit{}
	var gates cachefix.Gates
	if err := readJSON(filepath.Join(r.userspace(), "model-gates.json"), &gates); err != nil {
		return out
	}
	x, err := cachefix.OpenX86(dir)
	if err != nil {
		return out
	}
	defer x.Close()
	plan, err := x.ModelGates(gates, r.Target)
	if err != nil {
		return out
	}
	for _, n := range plan.Names() {
		out[n] = plan.Edits(n)
	}
	return out
}

// matchInput says how the family in DYLD relates to the cache the artifact was made from: "as-built", or the sorted
// groups of later edits that had to be taken back out of it. Each file that differs may lose any combination of the
// groups that edit it, the largest first. Anything else is another cache and is refused.
func matchInput(ctx context.Context, dyld string, inputs map[string]string, workspace string, edits map[string]map[string][]cachefix.Edit) (any, error) {
	current, err := cacheFiles(dyld)
	if err != nil {
		return nil, err
	}
	want := slices.Sorted(mapKeys(inputs))
	if !slices.Equal(want, current) {
		return nil, refuse("the artifact was made from cache files %s, this image has %s", pyStrings(want), pyStrings(current))
	}
	var differ []string
	for _, name := range current {
		have, err := fileSHA256(ctx, filepath.Join(dyld, name))
		if err != nil {
			return nil, err
		}
		if have != inputs[name] {
			differ = append(differ, name)
		}
	}
	if len(differ) == 0 {
		return "as-built", nil
	}
	taken := map[string]bool{}
	for _, name := range differ {
		var groups []string
		for g, files := range edits {
			if len(files[name]) > 0 {
				groups = append(groups, g)
			}
		}
		sort.Strings(groups)
		masks := make([]uint, 0, 1<<len(groups))
		for m := uint(1); m < 1<<len(groups); m++ {
			masks = append(masks, m)
		}
		sort.SliceStable(masks, func(i, j int) bool { return bits.OnesCount(masks[i]) > bits.OnesCount(masks[j]) })
		matched := false
		for _, m := range masks {
			var chosen []string
			var list []cachefix.Edit
			for i, g := range groups {
				if m>>i&1 == 1 {
					chosen, list = append(chosen, g), append(list, edits[g][name]...)
				}
			}
			sum, ok, err := unedited(ctx, filepath.Join(dyld, name), list, workspace)
			if err != nil {
				return nil, err
			}
			if ok && sum == inputs[name] {
				for _, g := range chosen {
					taken[g] = true
				}
				matched = true
				break
			}
		}
		if !matched {
			named := "no later edits"
			if len(groups) > 0 {
				named = pyStrings(groups)
			}
			return nil, refuse("the artifact was made from another cache (differs: %s; %s matches with no combination of %s taken out); rebuild it from this image's OS cryptex", pyStrings(differ), name, named)
		}
	}
	out := []any{}
	for _, g := range slices.Sorted(mapKeys(taken)) {
		out = append(out, g)
	}
	return out, nil
}

// replaceCache replaces the x86_64 family in DYLD by the artifact's files, each written to a new file and given the
// owner, mode and flags of the old main cache file; it returns the names removed and installed.
func replaceCache(ctx context.Context, rep *work.Report, dyld string, a *artifact) (removed, installed []string, err error) {
	var ref syscall.Stat_t
	if err := syscall.Stat(filepath.Join(dyld, cachefix.Stem), &ref); err != nil {
		return nil, nil, err
	}
	if removed, err = cacheFiles(dyld); err != nil {
		return nil, nil, err
	}
	drop := func(name string) error {
		path := filepath.Join(dyld, name)
		// the file's own flags, also when it is a link
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_SYMLINK, 0)
		if err != nil {
			return err
		}
		err = unix.Fchflags(fd, 0)
		unix.Close(fd)
		if err != nil {
			return err
		}
		return os.Remove(path)
	}
	for _, name := range removed {
		if err := drop(name); err != nil {
			return nil, nil, err
		}
	}
	put := func(name string, mode uint32) error {
		temporary, target := filepath.Join(dyld, ".new-"+name), filepath.Join(dyld, name)
		if err := copyPlain(ctx, rep, filepath.Join(a.dir, name), temporary); err != nil {
			return err
		}
		if err := syscall.Chown(temporary, int(ref.Uid), int(ref.Gid)); err != nil {
			return err
		}
		if err := syscall.Chmod(temporary, mode); err != nil {
			return err
		}
		if err := os.Rename(temporary, target); err != nil {
			return err
		}
		return syscall.Chflags(target, int(ref.Flags))
	}
	for _, name := range a.files {
		if err := put(name, uint32(ref.Mode)&0o7777); err != nil {
			return nil, nil, err
		}
	}
	installed = slices.Clone(a.files)
	// the family's guest metadata: any earlier one goes, the artifact's comes with its cache; never executable
	if _, err := os.Lstat(filepath.Join(dyld, sidecar)); err == nil {
		if err := drop(sidecar); err != nil {
			return nil, nil, err
		}
		removed = append(removed, sidecar)
	}
	if regular(filepath.Join(a.dir, sidecar)) {
		if err := put(sidecar, uint32(ref.Mode)&0o644); err != nil {
			return nil, nil, err
		}
		installed = append(installed, sidecar)
	}
	return removed, installed, nil
}

// fnmatch is Python's fnmatch.fnmatchcase: * any run, ? any one, [seq] and [!seq] a set; a slash is a character
// like any other.
func fnmatch(name, pattern string) bool {
	var b strings.Builder
	b.WriteString(`(?s)\A`)
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(pattern) && pattern[j] == '!' {
				j++
			}
			if j < len(pattern) && pattern[j] == ']' {
				j++
			}
			for j < len(pattern) && pattern[j] != ']' {
				j++
			}
			if j >= len(pattern) {
				b.WriteString(`\[`)
				continue
			}
			set := strings.ReplaceAll(pattern[i+1:j], `\`, `\\`)
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			} else if strings.HasPrefix(set, "^") {
				set = `\` + set
			}
			b.WriteString("[" + set + "]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`\z`)
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(name)
}

// stillLoaded splits the images of the family that are files of the System, dyld aside: those a pattern allows to
// stay because no process loads them on this Mac, and those dyld would load from the disk.
func stillLoaded(system string, images, allowed, retiring []string) (kept, left []string) {
	for _, p := range cachefix.Overridden(system, images) {
		rel := strings.TrimLeft(p, "/")
		if slices.Contains(retiring, rel) {
			continue
		}
		if slices.ContainsFunc(allowed, func(pattern string) bool { return fnmatch(rel, pattern) }) {
			kept = append(kept, p)
		} else {
			left = append(left, p)
		}
	}
	return kept, left
}

// fold builds the new sealed OS cryptex in Preboot's folder CURRENT and puts it in place: the present one's files with
// the x86_64 family replaced by the artifact's, the model gates renamed in it when the image had them, 4 KiB code
// pages, every Swift metadata reference checked, copied into an image sized to what it holds, sealed. Until the new
// image is sealed, Preboot's image is not touched and a stop removes what was begun. CHECK is asked, with the image
// paths of the new family, before the new image takes the old one's place.
func (r *Rebuild) fold(ctx context.Context, rep *work.Report, current string, a *artifact, workspace string, record *pyjson.Object, check func(images []string) error) (images []string, err error) {
	run := r.apple()
	workImage := filepath.Join(current, foldWork)
	discard := func() error {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachLimit)
		defer cancel()
		return errors.Join(r.remove(end, workImage), r.remove(end, builtPath(workImage)))
	}
	if err := discard(); err != nil {
		return nil, err
	}
	placed := false
	defer func() {
		if err != nil && !placed {
			err = errors.Join(err, discard())
		}
	}()
	var v views
	var meta rootMeta
	err = func() error {
		built, err := r.view(ctx, &v, filepath.Join(current, "os.dmg"), workspace, "built-os", false)
		if err != nil {
			return err
		}
		edits, err := r.laterEdits(filepath.Join(built, dyldDir), a)
		if err != nil {
			return err
		}
		input, err := matchInput(ctx, filepath.Join(built, dyldDir), a.inputs, workspace, edits)
		if err != nil {
			return err
		}
		record.Set("input", input)
		size, err := logicalSize(ctx, built)
		if err != nil {
			return err
		}
		for _, name := range a.files {
			st, err := os.Stat(filepath.Join(a.dir, name))
			if err != nil {
				return err
			}
			size += st.Size()
		}
		if err := newImage(ctx, workImage, r.sized(size+2<<30), built, run); err != nil {
			return err
		}
		if meta, err = metaOf(built); err != nil {
			return err
		}
		mount, err := r.view(ctx, &v, workImage, workspace, "folded-os", true)
		if err != nil {
			return err
		}
		if err := copyTree(ctx, built, mount, run); err != nil {
			return err
		}
		dyld := filepath.Join(mount, dyldDir)
		removed, installed, err := replaceCache(ctx, rep, dyld, a)
		if err != nil {
			return err
		}
		record.Set("removed", removed).Set("installed", installed)
		// the image's cache had the model gates and the family predates them: they are renamed in the new family
		groups, _ := input.([]any)
		gates := map[string][]cachefix.Edit{}
		if slices.Contains(groups, any("model-gates")) {
			if gates = r.modelGates(dyld); len(gates) == 0 {
				return refuse("the image has the model gates but the rebuilt family does not list this Mac")
			}
		}
		gated := pyjson.New()
		for _, name := range slices.Sorted(mapKeys(gates)) {
			if err := applyFold(filepath.Join(dyld, name), gates[name]); err != nil {
				return err
			}
			if _, err := cachefix.Resign(filepath.Join(dyld, name), true); err != nil {
				return err
			}
			list := []any{}
			for _, e := range gates[name] {
				list = append(list, e.Reason)
			}
			gated.Set(name, list)
		}
		record.Set("model_gates", gated)
		resigned := []any{}
		for _, name := range a.files {
			if _, isGated := gates[name]; isGated || strings.HasSuffix(name, ".map") || strings.HasSuffix(name, ".atlas") {
				continue
			}
			wrote, err := cachefix.Resign(filepath.Join(dyld, name), false)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if wrote {
				resigned = append(resigned, name)
			}
		}
		for _, name := range slices.Sorted(mapKeys(gates)) {
			resigned = append(resigned, name)
		}
		record.Set("resigned_4k", resigned)
		count, totals, issues, err := cachefix.VerifySwift(dyld, "x86_64")
		if err != nil {
			return err
		}
		if len(issues) > 0 {
			return refuse("%d bad Swift metadata references, first: %s", len(issues), issues[0])
		}
		record.Set("swift_references_x86_64", pyjson.New().Set("images", int64(count)).Set("types", totals.Types).
			Set("proto", totals.Proto).Set("protos", totals.Protos).Set("bad", int64(0)))
		if images, err = cachefix.ImagePaths(dyld); err != nil {
			return err
		}
		record.Set("images", int64(len(images)))
		return meta.apply(mount)
	}()
	if err = errors.Join(err, v.close()); err != nil {
		return nil, err
	}
	// the image is made at the files' logical size, but most are stored compressed and the whole image is allocated
	// later: the volume is copied into one sized to what it holds, and that one is sealed
	sizes, err := r.compact(ctx, workImage, workspace, meta)
	if err != nil {
		return nil, err
	}
	record.Set("image_size", pyjson.New().Set("built", sizes.Built).Set("used", sizes.Used).Set("size", sizes.Size))
	line, err := seal(ctx, workImage, run)
	if err != nil {
		return nil, err
	}
	record.Set("seal", line)
	if err := check(images); err != nil {
		return nil, err
	}
	if placed, err = install(ctx, r.PrebootRoot, r.Group, "cache", run); err != nil {
		if placed {
			err = errors.Join(errPlaced, err)
		}
		return nil, err
	}
	return images, nil
}

// applyFold writes EDITS into the file at PATH, each only over its expected bytes.
func applyFold(path string, edits []cachefix.Edit) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, e := range edits {
		got := make([]byte, len(e.Before))
		if _, err := io.ReadFull(io.NewSectionReader(f, e.Offset, int64(len(got))), got); err != nil || string(got) != string(e.Before) {
			return refuse("%s: %s: the bytes at %d are not the expected ones", filepath.Base(path), e.Reason, e.Offset)
		}
		if _, err := f.WriteAt(e.After, e.Offset); err != nil {
			return err
		}
	}
	return f.Close()
}

// install is fold.py install: the checks, the new cryptex, the roots removed from the System, the gate, the record.
func (r *Rebuild) install(ctx context.Context, rep *work.Report, family string, left *string) error {
	started := r.now()
	a, err := loadArtifact(family)
	if err != nil {
		return err
	}
	rev, err := readReviewed(filepath.Join(r.Recipe, "build/fold/providers.txt"))
	if err != nil {
		return err
	}
	if err := checkRoots(a.roots, rev); err != nil {
		return err
	}
	providers, err := checkProviders(ctx, r.System, a)
	if err != nil {
		return err
	}
	workspace, err := os.MkdirTemp(r.Temp, "golden-gate-shared-cache-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(workspace)) }()
	real, _ := filepath.EvalSymlinks(family)
	record := pyjson.New().Set("artifact", filepath.Base(real)).Set("generator_revision", a.revision).
		Set("generator_commit", a.commit).Set("generator_dirty", a.dirty).Set("providers", providers)
	if _, err := r.apple()(ctx, diskutil, "enableOwnership", r.PrebootDevice); err != nil {
		return err
	}
	*left = "Preboot holds the OS cryptex it had; the unfinished new one was removed. The System still has every provider file."
	current := filepath.Join(r.Preboot, r.Group, "cryptex1/current")
	images, err := r.fold(ctx, rep, current, a, workspace, record, func(images []string) error {
		// what the gate below will find once the roots are gone, asked before anything is replaced
		if _, left := stillLoaded(r.System, images, rev.notLoaded, a.roots); len(left) > 0 {
			return refuse("%d cache image(s) still on disk, dyld would load them: %s", len(left), pyStrings(left))
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errPlaced) {
			*left = "The new OS cryptex may be in place on Preboot without its clone. The System still has every provider file. This install needs to be made again from the start."
		}
		return err
	}
	*left = "The new OS cryptex is on Preboot. Some provider files may be gone from the System and the fold's record is not written. This install needs to be made again from the start."
	for _, root := range a.roots {
		path := filepath.Join(r.System, root)
		if err := syscall.Chflags(path, 0); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		r.say("golden-gate-shared-cache: removed /%s", root)
	}
	kept, leftOn := stillLoaded(r.System, images, rev.notLoaded, nil)
	if len(leftOn) > 0 {
		return refuse("%d cache image(s) still on disk, dyld would load them: %s", len(leftOn), pyStrings(leftOn))
	}
	if kept == nil {
		kept = []string{}
	}
	record.Set("left_on_disk_not_loaded", kept).Set("seconds", seconds(r.now().Sub(started)))
	out := filepath.Join(r.System, foldRecord)
	if err := os.WriteFile(out, append(pyjson.Dumps(record, 2, false), '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(out, 0o644); err != nil {
		return err
	}
	short := pyjson.New()
	for _, k := range record.Keys() {
		if k != "providers" {
			short.Set(k, record.Get(k))
		}
	}
	r.say("golden-gate-shared-cache: %s", pyjson.Dumps(short, -1, false))
	return nil
}
