package recipe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// Edits makes the changed file of a declared path. work/patch implements it; this package only says which edit specs apply,
// in which order, to which bytes.
type Edits interface {
	// Apply applies the edit specs of C in order to its input, signs the result once as the last spec that signs says, and
	// writes it to W. An error other than the end of CTX makes the path "unresolved", with the error's text as the reason:
	// expected bytes that are not there, a spec that cannot be read, a signature that cannot be made.
	Apply(ctx context.Context, c Change, w io.Writer) error
}

// Change is the edits of one path, from the bytes its first edit starts from.
type Change struct {
	Path  string     // the declared path on the installed system
	Specs []EditSpec // in set order; every one applies on this target
	Input io.ReaderAt
	Size  int64
	// File reads another file an edit needs, e.g. the signed program a spec's signature takes its entitlements from: a
	// layer's file as it was before any recipe (Kind "apple", "tahoe", "oclp" with Path), or a file of an input row (Kind
	// "hao" with Row and Source, the row itself when Source is empty).
	File func(FileRef) ([]byte, error)
}

// EditSpec names one edit spec of a recipe.
type EditSpec struct {
	Recipe string
	Spec   string // its file inside the recipe's folder, as patch.json names it: "edits/x.json"
	File   string // the same file's whole path
}

// FileRef names a file an edit reads besides its input.
type FileRef struct{ Kind, Path, Row, Source string }

// What an edit spec says that decides where its file is made. The edits themselves are the patch engine's.
var (
	// operations that are carried out on the target by their own tool: a path with one is deferred
	lateOps = []string{"metallib.rewrite", "kc.link", "cryptex.build", "hao.embed-stub", "hao.stamp", "kc.bind",
		"opencore.kernel-add", "opencore.kernel-patch", "opencore.set"}
	// and the argument that names an installed file such an operation reads: the path is made after it
	lateInputs = map[string][]string{"hao.stamp": {"kernel_collection"}, "kc.bind": {"kernel_collection"},
		"opencore.kernel-patch": {"kernel_collection"}}
)

const overlays = "overlays" // an "after" entry: every overlay file of the build installed first

// lateAfter are the installed paths SPEC's late operations read on the target.
func lateAfter(spec *pyjson.Object) []any {
	out := []any{}
	if late := get(spec, "late"); late != nil {
		op := str(get(late, "name"))
		for _, arg := range lateInputs[op] {
			if v := get(get(late, "args"), arg); truthy(v) {
				out = append(out, v)
			}
		}
		if kc := get(get(late, "args"), "kernel_collection"); truthy(kc) && !slices.Contains(out, kc) {
			out = append(out, kc)
		}
	}
	for _, e := range list(get(spec, "edits")) {
		if str(get(e, "kind")) != "op" {
			continue
		}
		for _, arg := range lateInputs[str(get(e, "op"))] {
			if v := get(get(e, "args"), arg); truthy(v) && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// facts are what composing a path found out besides its bytes.
type facts struct {
	base      *pyjson.Object // the file on the target the first edit starts from: path, sha256
	skipped   []any          // the writers left out for this target
	archive   *made          // a tree with each member's own attributes
	diskFiles map[string]string
	links     map[string]map[string]any
}

// composer makes the bytes of ledger entries.
type composer struct {
	ctx      context.Context
	tree     *Tree
	src      *sources
	edits    Edits
	platform *pyjson.Object // the target's platform_data
}

// compose is the files of one ledger entry (a tree yields many paths).
func (c *composer) compose(e *Entry, f *facts) (map[string][]byte, error) {
	specs := map[int][]*pyjson.Object{}
	for i, w := range e.Writers {
		if w.Action != "edits" {
			continue
		}
		var listSpecs []*pyjson.Object
		for _, rel := range w.specList() {
			spec, err := readObject(filepath.Join(c.tree.Patches, w.Recipe, rel))
			if err != nil {
				return nil, err
			}
			listSpecs = append(listSpecs, spec)
			// an edit spec with "when_target" applies only on a target whose platform_data has that key
			if key, ok := get(spec, "when_target").(string); ok && !c.platform.Has(key) {
				f.skipped = append(f.skipped, pyjson.New().Set("recipe", w.Recipe).Set("spec", w.Spec).
					Set("reason", "the target has no platform_data "+key))
				break
			}
		}
		specs[i] = listSpecs
	}
	isSkipped := func(w Writer) bool {
		return slices.ContainsFunc(f.skipped, func(s any) bool {
			return get(s, "recipe") == w.Recipe && (w.Action == "edits" && get(s, "spec") == w.Spec)
		})
	}
	var left []int
	after := []any{}
	for i, w := range e.Writers {
		if !isSkipped(w) {
			left = append(left, i)
			after = append(after, list(w.After)...)
		}
	}
	if len(left) == 0 {
		var why []string
		for _, s := range f.skipped {
			why = append(why, fmt.Sprintf("%s %s: %s", str(get(s, "recipe")), str(get(s, "spec")), str(get(s, "reason"))))
		}
		return nil, &skipped{strings.Join(why, "; ")}
	}
	if strings.HasPrefix(e.Path, "<") { // "<volume group UUID>/...": a folder only the target names
		return nil, &deferred{fmt.Sprintf("%s: its folder is named on the target", e.Path), after}
	}
	var data, original []byte
	have := false          // data holds the file so far
	var pending []EditSpec // edits not applied yet, on data
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		if c.edits == nil {
			return unresolvedf("%s: nothing was given that applies edit specs", e.Path)
		}
		var out bytes.Buffer
		err := c.edits.Apply(c.ctx, Change{Path: e.Path, Specs: pending, Input: bytes.NewReader(original), Size: int64(len(original)), File: c.file}, &out)
		pending = nil
		if err != nil {
			if c.ctx.Err() != nil {
				return context.Cause(c.ctx)
			}
			var s *work.Stop
			if errors.As(err, &s) && s.Why != "" {
				return &unresolved{s.Why}
			}
			return &unresolved{err.Error()}
		}
		data = out.Bytes()
		return nil
	}
	for _, i := range left {
		w := e.Writers[i]
		if w.Action == "origin" {
			o := w.Origin
			whole := func(b []byte, err error) error {
				// a whole file replaces what earlier writers made, signature included; their edits must still have applied
				if ferr := flush(); ferr != nil {
					return ferr
				}
				data, original, have = b, nil, true
				return err
			}
			switch {
			case truthy(get(o, "file")): // a file of the recipe folder, installed as it is
				if err := whole(os.ReadFile(filepath.Join(c.tree.Patches, w.Recipe, str(get(o, "file"))))); err != nil {
					return nil, err
				}
				f.base = nil
			case truthy(get(o, "build")): // the recipe's make.sh output (a file, or a tree)
				m, err := c.src.buildTree(w.Recipe, str(get(o, "build")), e.Path, w.Install)
				if err != nil {
					return nil, err
				}
				f.archive = m
				f.diskFiles = m.paths
				return m.files, nil
			case truthy(get(o, "moved_from")): // the target volume's own file, under its new path
				if err := whole(c.src.moved(str(get(o, "moved_from")))); err != nil {
					return nil, err
				}
				f.base = pyjson.New().Set("path", get(o, "moved_from")).Set("sha256", work.SHA256(data))
			case !truthy(get(o, "row")):
				return nil, &deferred{fmt.Sprintf("%s generates %s on the target", w.Recipe, e.Path), after}
			case w.Unpack: // as `tar -xp` / `ditto -x` unpacks SOURCE (ARCHIVE!MEMBER)
				source, ok := w.Source.(string)
				if !ok {
					return nil, fmt.Errorf("%s: %s is unpacked and names no source", w.Recipe, e.Path)
				}
				m, err := c.src.archiveTree(str(get(o, "row")), e.Path, source, w.Install, w.Exclude)
				if err != nil {
					return nil, err
				}
				f.archive = m
				return m.files, nil
			case w.Tree:
				diskFiles, links, err := c.src.rowTreePaths(str(get(o, "row")), e.Path, str(w.Source))
				if err != nil {
					return nil, err
				}
				if len(links) > 0 {
					f.links = links
				}
				f.diskFiles = diskFiles
				return nil, nil
			default:
				if err := whole(c.src.rowFile(str(get(o, "row")), e.Path, str(w.Source))); err != nil {
					return nil, err
				}
				f.base = nil
			}
			continue
		}
		writerSpecs := specs[i]
		var allAfter []any
		for _, spec := range writerSpecs {
			allAfter = append(allAfter, lateAfter(spec)...)
		}
		if truthy(w.After) { // an edit its recipe's step applies on the target, after those paths
			return nil, &deferred{fmt.Sprintf("%s: %s %s is applied on the target", e.Path, w.Recipe, w.Spec), append(allAfter, after...)}
		}
		for _, spec := range writerSpecs {
			if str(get(spec, "kind")) == "late" {
				name := str(get(get(spec, "late"), "name"))
				if name == "" {
					name = "late"
				}
				return nil, &deferred{fmt.Sprintf("%s is made on the target (%s)", e.Path, name), append(allAfter, after...)}
			}
			var late []string
			for _, x := range list(get(spec, "edits")) {
				if op := str(get(x, "op")); str(get(x, "kind")) == "op" && slices.Contains(lateOps, op) {
					late = append(late, op)
				}
			}
			if late != nil {
				slices.Sort(late)
				return nil, &deferred{fmt.Sprintf("%s is made on the target (%s)", e.Path, strings.Join(slices.Compact(late), ", ")), append(allAfter, after...)}
			}
		}
		if !have {
			var err error
			own := e.OwnTree
			switch {
			case own != nil && !truthy(w.Input): // the file the recipe's own tree installs
				var b []byte
				var ok bool
				if own.Unpack { // a member of the archive the recipe unpacks
					m, err := c.src.archiveTree(str(own.Row), own.Tree, str(own.Source), own.Install, own.Exclude)
					if err != nil {
						return nil, err
					}
					b, ok = m.files[e.Path]
				} else if truthy(own.Row) {
					diskFiles, _, err := c.src.rowTreePaths(str(own.Row), own.Tree, str(own.Source))
					if err != nil {
						return nil, err
					}
					if srcPath, found := diskFiles[e.Path]; found {
						if b, err = os.ReadFile(srcPath); err != nil {
							return nil, err
						}
						ok = true
					}
				}
				if !ok {
					return nil, unresolvedf("%s: not in %s tree %s", e.Path, own.Recipe, own.Tree)
				}
				data = b
			case truthy(w.Input) && truthy(get(w.Input, "row")):
				if data, err = c.src.rowFile(str(get(w.Input, "row")), e.Path, ""); err != nil {
					return nil, err
				}
			case truthy(w.Input):
				if data, err = c.src.base(str(get(w.Input, "path")), str(get(w.Input, "kind"))); err != nil {
					return nil, err
				}
				f.base = pyjson.New().Set("path", get(w.Input, "path")).Set("sha256", work.SHA256(data))
			default:
				if data, err = c.src.base(e.Path, e.Base.Kind); err != nil {
					return nil, err
				}
				f.base = pyjson.New().Set("path", e.Path).Set("sha256", work.SHA256(data))
			}
			have = true
		}
		if original == nil {
			original = data
		}
		for _, rel := range w.specList() {
			pending = append(pending, EditSpec{Recipe: w.Recipe, Spec: rel, File: filepath.Join(c.tree.Patches, w.Recipe, rel)})
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return map[string][]byte{e.Path: data}, nil
}

// file reads what an edit asks for besides its input.
func (c *composer) file(r FileRef) ([]byte, error) {
	if r.Kind == "hao" {
		return c.src.rowFile(r.Row, r.Source, r.Source)
	}
	return c.src.base(r.Path, r.Kind)
}

// originAttrs is what a path's last whole-file origin installs it with, when nothing edits it after and the origin is a tar
// member: its attributes, the tar's folders, and the row and tar.
func (c *composer) originAttrs(e *Entry) (map[string]any, map[string]map[string]any, string, error) {
	last := e.Writers[len(e.Writers)-1]
	if last.Action != "origin" || last.Tree || !truthy(get(last.Origin, "row")) {
		return nil, nil, "", nil
	}
	attrs, dirs, err := c.src.memberAttrs(str(get(last.Origin, "row")), str(last.Source))
	if err != nil || attrs == nil {
		return nil, nil, "", err
	}
	archive, _, _ := strings.Cut(str(last.Source), "!")
	return attrs, dirs, str(get(last.Origin, "row")) + "\x00" + archive, nil
}

var machoMagic = [][]byte{{0xcf, 0xfa, 0xed, 0xfe}, {0xca, 0xfe, 0xba, 0xbe}, {0xca, 0xfe, 0xba, 0xbf}}

func isMachO(b []byte) bool {
	return len(b) >= 4 && slices.ContainsFunc(machoMagic, func(m []byte) bool { return bytes.Equal(b[:4], m) })
}

// Outcome is what became of one declared path: "made", "deferred" (made on the target), "unresolved" (its source was not
// found), "skipped" (edits for other targets only) or "unpacked" (its recipe is in no selected pack).
type Outcome struct {
	Path, Outcome, Reason string
	Pack, Recipe          string   // the last writer and its pack
	Paths                 []string // the files it made
	After                 []string // a deferred path: what it comes after on the target
	entry                 *pyjson.Object
}

// JSON is the path's entry of report.json.
func (o Outcome) JSON() *pyjson.Object { return o.entry }

// materialise makes every path of L into OUT/<pack>/files with OUT/<pack>/manifest.json, and writes OUT/report.json and
// OUT/deferred.json.
func (c *composer) materialise(l *Ledger, out string, packOf func(string) (string, bool), phaseOf func(string) any, only []string, rep *work.Report) ([]Outcome, error) {
	manifests := map[string]map[string]any{}
	var packs []string
	manifest := func(pack string) map[string]any {
		if manifests[pack] == nil {
			manifests[pack] = map[string]any{"format": 1, "pack": pack, "phase": phaseOf(pack), "files": map[string]any{}}
			packs = append(packs, pack)
		}
		return manifests[pack]
	}
	sub := func(m map[string]any, key string) map[string]any {
		if m[key] == nil {
			m[key] = map[string]any{}
		}
		return m[key].(map[string]any)
	}
	var report []Outcome
	carried := map[string]bool{} // recipe, row, tar: a report entry lists that tar's folders
	for _, path := range slices.Sorted(maps.Keys(l.Entries)) {
		if err := context.Cause(c.ctx); err != nil {
			return nil, err
		}
		if only != nil && !slices.Contains(only, path) {
			continue
		}
		e := l.Entries[path]
		lastWriter := e.Writers[len(e.Writers)-1]
		last := lastWriter.Recipe
		pack, packed := packOf(last)
		var packValue any
		if packed {
			packValue = pack
		}
		writers := []any{}
		for _, w := range e.Writers {
			writers = append(writers, w.Recipe)
		}
		unpacked := func() {
			report = append(report, Outcome{Path: path, Outcome: "unpacked", Reason: last + " is in no pack", entry: pyjson.New().Set("path", path).Set("outcome", "unpacked").Set("reason", last+" is in no pack").Set("pack", nil)})
		}
		item(rep, path)
		if lastWriter.Action == "origin" && truthy(get(lastWriter.Origin, "folder")) {
			// a declared folder: made with its install mode and owner, empty or not
			if !packed {
				unpacked()
				continue
			}
			mode, owner := any("0755"), any("root:wheel")
			if v := get(lastWriter.Install, "mode"); has(lastWriter.Install, "mode") && truthy(lastWriter.Install) {
				mode = v
			}
			if v := get(lastWriter.Install, "owner"); has(lastWriter.Install, "owner") && truthy(lastWriter.Install) {
				owner = v
			}
			sub(manifest(pack), "dirs")[path] = map[string]any{"mode": mode, "owner": owner}
			report = append(report, Outcome{Path: path, Outcome: "made", Pack: pack, Recipe: last, entry: pyjson.New().Set("path", path).Set("outcome", "made").Set("files", 0).Set("pack", pack).Set("recipe", last).
				Set("writers", writers).Set("paths", []any{}).Set("dirs", []any{path}).Set("folder", true)})
			continue
		}
		var f facts
		files, err := c.compose(e, &f)
		var (
			sk *skipped
			df *deferred
			un *unresolved
			pe *fs.PathError
		)
		switch {
		case err == nil:
		case c.ctx.Err() != nil:
			return nil, context.Cause(c.ctx)
		case errors.As(err, &sk):
			report = append(report, Outcome{Path: path, Outcome: "skipped", Reason: sk.msg, Pack: pack, Recipe: last, entry: pyjson.New().Set("path", path).Set("outcome", "skipped").Set("reason", sk.msg).Set("pack", packValue).Set("recipe", last)})
			continue
		case errors.As(err, &df):
			var after []string
			for _, a := range df.after {
				after = append(after, pyStr(a))
			}
			report = append(report, Outcome{Path: path, Outcome: "deferred", Reason: df.msg, Pack: pack, Recipe: last, After: after, entry: pyjson.New().Set("path", path).Set("outcome", "deferred").Set("reason", df.msg).Set("pack", packValue).Set("recipe", last).
				Set("after", append([]any{}, df.after...))})
			continue
		case errors.As(err, &un), errors.As(err, &pe):
			reason := osText(err)
			report = append(report, Outcome{Path: path, Outcome: "unresolved", Reason: reason, Pack: pack, entry: pyjson.New().Set("path", path).Set("outcome", "unresolved").Set("reason", reason).Set("pack", packValue)})
			continue
		default:
			return nil, err
		}
		var own []string // declared on their own: made there
		for p := range files {
			if _, declared := l.Entries[p]; p != path && declared {
				own = append(own, p)
			}
		}
		for p := range f.diskFiles {
			if _, declared := l.Entries[p]; p != path && declared {
				own = append(own, p)
			}
		}
		slices.Sort(own)
		for _, p := range own {
			delete(files, p)
			delete(f.diskFiles, p)
		}
		if !packed {
			unpacked()
			continue
		}
		m := manifest(pack)
		var install any
		for i := len(e.Writers) - 1; i >= 0; i-- {
			if truthy(e.Writers[i].Install) {
				install = e.Writers[i].Install
				break
			}
		}
		seed := lastWriter.Content == "seed"
		attrs, dirs, archive, err := c.originAttrs(e)
		if err != nil {
			return nil, err
		}
		if f.archive != nil { // an archive tree: each member's own attributes
			dirs = f.archive.dirs
		}
		var names []string
		if f.diskFiles != nil {
			names = slices.Sorted(maps.Keys(f.diskFiles))
			type written struct {
				sum   string
				machO bool
			}
			res := make([]written, len(names))
			madeDirs := make(map[string]bool)
			for _, p := range names {
				dir := filepath.Dir(filepath.Join(out, pack, "files", p))
				if !madeDirs[dir] {
					if err := os.MkdirAll(dir, 0o777); err != nil {
						return nil, err
					}
					madeDirs[dir] = true
				}
			}
			g, gctx := errgroup.WithContext(c.ctx)
			g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
			for i, p := range names {
				srcPath := f.diskFiles[p]
				dest := filepath.Join(out, pack, "files", p)
				g.Go(func() error {
					sum, machO, n, err := copyAndHashOverlay(gctx, srcPath, dest)
					if err != nil {
						return err
					}
					add(rep, n)
					res[i] = written{sum: sum, machO: machO}
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return nil, err
			}
			for i, p := range names {
				if f.archive != nil {
					entry := maps.Clone(f.archive.meta[p])
					entry["sha256"] = res[i].sum
					sub(m, "files")[p] = entry
					continue
				}
				first := func(key string, otherwise any) any {
					if v := get(install, key); truthy(v) {
						return v
					}
					if v := attrs[key]; truthy(v) {
						return v
					}
					return otherwise
				}
				mode := "0644"
				if res[i].machO {
					mode = "0755"
				}
				entry := map[string]any{"sha256": res[i].sum, "mode": first("mode", mode), "owner": first("owner", "root:wheel"), "flags": []any{}}
				if has(install, "flags") {
					entry["flags"] = get(install, "flags")
				}
				if seed {
					entry["content"], entry["reason"] = "seed", lastWriter.Reason
				}
				if mtime, ok := attrs["mtime"]; ok && !truthy(get(install, "mode")) {
					entry["mtime"] = mtime // as `tar -x` leaves it
				}
				sub(m, "files")[p] = entry
			}
		} else {
			names = slices.Sorted(maps.Keys(files))
			for _, p := range names {
				data := files[p]
				dest := filepath.Join(out, pack, "files", p)
				// as Python writes them: the umask decides the modes of an overlay's own files
				if err := os.MkdirAll(filepath.Dir(dest), 0o777); err != nil {
					return nil, err
				}
				if err := os.WriteFile(dest, data, 0o666); err != nil {
					return nil, err
				}
				add(rep, int64(len(data)))
				if f.archive != nil {
					entry := maps.Clone(f.archive.meta[p])
					entry["sha256"] = work.SHA256(data)
					sub(m, "files")[p] = entry
					continue
				}
				first := func(key string, otherwise any) any {
					if v := get(install, key); truthy(v) {
						return v
					}
					if v := attrs[key]; truthy(v) {
						return v
					}
					return otherwise
				}
				mode := "0644"
				if isMachO(data) {
					mode = "0755"
				}
				entry := map[string]any{"sha256": work.SHA256(data), "mode": first("mode", mode), "owner": first("owner", "root:wheel"), "flags": []any{}}
				if has(install, "flags") {
					entry["flags"] = get(install, "flags")
				}
				if seed {
					entry["content"], entry["reason"] = "seed", lastWriter.Reason
				}
				if mtime, ok := attrs["mtime"]; ok && !truthy(get(install, "mode")) {
					entry["mtime"] = mtime // as `tar -x` leaves it
				}
				sub(m, "files")[p] = entry
			}
		}
		for d, a := range dirs {
			sub(m, "dirs")[d] = a
		}
		linked := map[string]map[string]any{}
		if f.archive != nil {
			maps.Copy(linked, f.archive.links)
		}
		maps.Copy(linked, f.links)
		for p, a := range linked {
			sub(m, "links")[p] = a
		}
		r := pyjson.New().Set("path", path).Set("outcome", "made").Set("files", len(names)).Set("pack", pack).
			Set("recipe", last).Set("writers", writers).Set("paths", names)
		if f.base != nil {
			r.Set("base", with(f.base, "edited", true)) // the bytes the first edit reads must be these
		} else if len(names) == 1 && names[0] == path {
			// a whole file that replaces one a layer installed: what is expected to be there
			if data, err := c.src.base(path, e.Base.Kind); err == nil {
				r.Set("base", pyjson.New().Set("path", path).Set("sha256", work.SHA256(data)).Set("edited", false))
			} else if !errors.As(err, &un) && !errors.As(err, &df) && !errors.As(err, &pe) {
				return nil, err
			}
		}
		if own != nil {
			r.Set("declared_separately", own)
		}
		if f.skipped != nil {
			r.Set("skipped_writers", f.skipped) // edit specs for other targets
		}
		if key := last + "\x00" + archive; archive != "" && len(dirs) > 0 && !carried[key] {
			carried[key] = true
			r.Set("dirs", slices.Sorted(maps.Keys(dirs))) // the recipe's `tar -x` creates these, files under them or not
		}
		if f.archive != nil {
			r.Set("archive", true)
			if len(f.archive.dirs) > 0 {
				r.Set("dirs", slices.Sorted(maps.Keys(f.archive.dirs))) // made, or given their attributes when there
			}
			if len(f.archive.links) > 0 {
				r.Set("links", slices.Sorted(maps.Keys(f.archive.links)))
			}
		}
		report = append(report, Outcome{Path: path, Outcome: "made", Pack: pack, Recipe: last, Paths: names, entry: r})
	}
	for _, pack := range packs {
		if err := os.MkdirAll(filepath.Join(out, pack), 0o777); err != nil {
			return nil, err
		}
		if err := writeJSON(filepath.Join(out, pack, "manifest.json"), manifests[pack], true); err != nil {
			return nil, err
		}
	}
	all := []any{}
	var waiting []*pyjson.Object
	for _, r := range report {
		all = append(all, r.entry)
		if r.Outcome == "deferred" {
			d := pyjson.New()
			for _, k := range []string{"path", "recipe", "pack", "reason", "after"} {
				d.Set(k, get(r.entry, k))
			}
			waiting = append(waiting, d)
		}
	}
	if err := writeJSON(filepath.Join(out, "report.json"), all, false); err != nil {
		return nil, err
	}
	return report, writeJSON(filepath.Join(out, "deferred.json"), deferredOrder(waiting), false)
}

func writeJSON(file string, v any, sort bool) error {
	return os.WriteFile(file, append(pyjson.Dumps(v, 1, sort), '\n'), 0o666)
}

// deferredOrder puts the deferred paths in an order where each comes after what it names: a path, or "overlays", which
// means after every overlay file and every other deferred path that does not itself wait for "overlays".
func deferredOrder(waiting []*pyjson.Object) []any {
	pending := map[string]*pyjson.Object{}
	for _, d := range waiting {
		pending[str(get(d, "path"))] = d
	}
	waits := func(d *pyjson.Object) bool { return slices.Contains(list(get(d, "after")), any(overlays)) }
	done := map[string]bool{}
	out := []any{}
	for len(pending) > 0 {
		lastOnes := 0
		for _, d := range pending {
			if waits(d) {
				lastOnes++
			}
		}
		var ready []string
		for p, d := range pending {
			ok := !waits(d) || lastOnes == len(pending)
			for _, a := range list(get(d, "after")) {
				name, isText := a.(string)
				if a == any(overlays) {
					continue
				}
				if _, waitsFor := pending[name]; !(isText && done[name]) && isText && waitsFor {
					ok = false
				}
			}
			if ok {
				ready = append(ready, p)
			}
		}
		if ready == nil { // a cycle: report it in path order rather than loop
			ready = slices.Collect(maps.Keys(pending))
		}
		slices.Sort(ready)
		for _, p := range ready {
			out = append(out, pending[p])
			delete(pending, p)
			done[p] = true
		}
	}
	return out
}

// item and add report progress; a test may run without a Report.
func item(rep *work.Report, name string) {
	if rep != nil {
		rep.Item(name)
	}
}

func add(rep *work.Report, n int64) {
	if rep != nil {
		rep.Add(n)
	}
}

// copyAndHashOverlay streams SRC to DEST (0666, masked by umask as os.WriteFile does) while computing its SHA-256
// and checking the first 4 bytes for Mach-O magic, keeping memory bounded to 64 KiB per worker.
func copyAndHashOverlay(ctx context.Context, src, dest string) (sum string, machO bool, total int64, err error) {
	in, err := os.Open(src)
	if err != nil {
		return "", false, 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return "", false, 0, err
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	var head [4]byte
	headLen := 0
	for {
		if cerr := context.Cause(ctx); cerr != nil {
			out.Close()
			return "", false, total, cerr
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if headLen < 4 {
				copied := copy(head[headLen:], chunk)
				headLen += copied
			}
			_, _ = h.Write(chunk)
			if _, werr := out.Write(chunk); werr != nil {
				out.Close()
				return "", false, total, werr
			}
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return "", false, total, rerr
		}
	}
	if err := out.Close(); err != nil {
		return "", false, total, err
	}
	return hex.EncodeToString(h.Sum(nil)), isMachO(head[:headLen]), total, nil
}
