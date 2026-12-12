// Package runtime makes, on the user's Mac, the files of a hao runtime payload that a release cannot carry because
// they hold Apple's bytes: the x86_64 launcher ("stub") of each ARM-only program, and the fixed dyld. It is the Go
// form of hao-runtime's tools/hao-runtime-on-mac (not its --install-live) with the parts of hao-embed, hao_root.py,
// stub_identity_gate.py and dyld-ignition-fix.py that it runs. Every file made must have the sha256 the payload's
// manifest records, or Make fails; nothing else decides what a Mac will trust.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/edit/codesig"
	"github.com/lythka/hao/core/pyjson"
)

// Archive names what Make reads and where it writes.
type Archive struct {
	Top     string            // the unpacked public runtime archive: Top/payload is completed in place
	Root    string            // the release's System root (a read-only mount of the IPSW's system image, or a copy)
	X86     string            // the folder of its x86_64 dyld shared cache
	Cryptex map[string]string // the IPSW's cryptexes mounted on their own, by name ("OS", "App"); nil if under Root
	Jobs    int               // how many stubs codesign signs at once; 0: one per CPU
}

// Made says what Make did.
type Made struct {
	Stubs    int    // stubs written to payload/embed/stubs
	Dyld     bool   // payload/replace/dyld was written
	Pinned   int    // files codesign signed with a larger reservation than the pinned one, trimmed to it
	Matching int    // files of the payload that match payload-manifest.json
	Later    int    // AOT caches the manifest lists: made after the first boot
	Manifest []byte // the record of the stubs, as hao-embed's manifest.json (what payload/embed/manifest.json pins when Root is the whole system)
	Log      []string
}

const tool = "hao-runtime-on-mac"

func stop(what, why, left string, err error, do ...string) *work.Stop {
	return &work.Stop{What: what, Why: why, Left: left, Do: do, Err: err}
}

const untouched = "The runtime payload is as it was: nothing was written."

// Make fills the launchers of Top/payload/embed/stubs from the release's skeletons and the programs under Root, makes
// Top/payload/replace/dyld if the payload lists one, and then checks every file the payload's manifest lists (AOT
// caches may be absent) and that the payload holds nothing else. It runs as an ordinary user and refuses root.
// Each output is written to a new file and renamed into place; no output path is followed through a link. A failure
// before the first stub is written leaves the payload as it was; one after it leaves stubs that the next run makes
// again.
func Make(ctx context.Context, rep *work.Report, a Archive) (Made, error) {
	return stageTo(ctx, rep, a, "")
}

// stageTo builds stubs and optional fixed dyld from read-only inputs into stageDir (or Top/payload when stageDir == "")
// and verifies the resulting payload against payload-manifest.json.
func stageTo(ctx context.Context, rep *work.Report, a Archive, stageDir string) (Made, error) {
	var made Made
	if os.Geteuid() == 0 {
		return made, stop("The launchers are not made as root", "this step needs no privileges and refuses them", untouched,
			nil, "Run it as an ordinary user.")
	}
	root, err1 := filepath.Abs(a.Root)
	x86, err2 := filepath.Abs(a.X86)
	top, err3 := filepath.Abs(a.Top)
	if err := errors.Join(err1, err2, err3); err != nil {
		return made, stop("The runtime's folders could not be named", err.Error(), untouched, err)
	}
	pay := filepath.Join(top, "payload")
	for _, p := range []string{pay, filepath.Join(pay, "payload-manifest.json")} {
		if isLink(p) {
			return made, stop("The runtime payload is not a plain folder", p+" is a symbolic link", untouched, nil,
				"Unpack the runtime archive again.")
		}
	}
	files, err := manifestFiles(filepath.Join(pay, "payload-manifest.json"))
	if err != nil {
		return made, stop("The runtime payload's list could not be read", err.Error(), untouched, err, "Unpack the runtime archive again.")
	}
	embed, err := readObject(filepath.Join(pay, "embed", "manifest.json"))
	if err != nil {
		return made, stop("The list of launchers could not be read", err.Error(), untouched, err, "Unpack the runtime archive again.")
	}
	stub, skeletons := filepath.Join(top, "build", "hao-stub"), filepath.Join(pay, "embed", "skeletons")
	for _, c := range [][2]string{{root, "ROOT"}, {x86, "X86"}, {stub, "build/hao-stub"}, {skeletons, "payload/embed/skeletons"}} {
		if _, err := os.Stat(c[0]); err != nil {
			return made, stop("A folder the launchers are made from is missing", fmt.Sprintf("%s not found: %s", c[1], c[0]), untouched, err)
		}
	}
	entries := embed.Get("files")
	list, _ := entries.([]any)
	var programs []string
	var dropped strings.Builder
	for _, e := range list {
		o, _ := e.(*pyjson.Object)
		p, ok := str(o, "path")
		if !ok {
			return made, stop("The list of launchers could not be read", "an entry names no path", untouched, nil)
		}
		programs = append(programs, filepath.Join(root, p))
		ds := o.Obj("constraints").List("dropped")
		for _, x := range ds { // the payload build's decision, from its manifest
			do, _ := x.(*pyjson.Object)
			slot, _ := str(do, "slot")
			cdhash, _ := str(do, "cdhash")
			sum, _ := str(do, "sha256")
			fmt.Fprintf(&dropped, "%s %s %s %s\n", p, slot, cdhash, sum)
		}
	}

	stubs, manifest, lines, err := makeStubs(ctx, rep, a, root, x86, stub, skeletons, programs, []byte(dropped.String()))
	made.Log = lines
	if err != nil {
		var s *work.Stop
		if errors.As(err, &s) {
			return made, err
		}
		return made, stop("The launchers could not be made", err.Error(), untouched, err)
	}
	made.Manifest = manifest

	// from here outputs are written strictly into outPay (stageDir when pure, or pay for in-place Make)
	outPay := pay
	overlayDir := ""
	if stageDir != "" {
		outPay = stageDir
		overlayDir = stageDir
	}
	const left = "The runtime payload is not complete: run this step again."
	dir, err := realDir(outPay, "embed/stubs")
	if err != nil {
		return made, stop("The launchers could not be stored", err.Error(), left, err)
	}
	names := make([]string, 0, len(stubs))
	for n := range stubs {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		data := stubs[n]
		if want, ok := files["embed/stubs/"+n]; ok {
			var changed bool
			if data, changed = codesig.Pin(data, want); changed {
				made.Pinned++
			}
		}
		if err := publish(data, dir, n, 0o644); err != nil {
			dir.Close()
			return made, stop("A launcher could not be stored", err.Error(), left, err)
		}
		made.Stubs++
	}
	dir.Close()
	if want, ok := files["replace/dyld"]; ok {
		dir, err := realDir(outPay, "replace")
		if err != nil {
			return made, stop("The fixed dyld could not be stored", err.Error(), left, err)
		}
		defer dir.Close()
		src := filepath.Join(root, "usr/lib/dyld")
		data, err := os.ReadFile(src)
		if err != nil {
			return made, stop("dyld could not be read", err.Error(), left, err)
		}
		fixed, affected, err := fixDyld(ctx, src, data)
		if err != nil {
			return made, stop("dyld could not be fixed", err.Error(), left, err)
		}
		if !affected {
			return made, stop("dyld could not be fixed", "this dyld is not affected, but the payload lists a fixed one", left, nil)
		}
		fixed, changed := codesig.Pin(fixed, want)
		if changed {
			made.Pinned++
		}
		if err := publish(fixed, dir, "dyld", 0o755); err != nil {
			return made, stop("The fixed dyld could not be stored", err.Error(), left, err)
		}
		made.Dyld = true
	}
	bad, ok, later, err := inventory(ctx, rep, pay, overlayDir, files)
	if err != nil {
		return made, stop("The runtime payload could not be checked", err.Error(), left, err)
	}
	made.Matching, made.Later = ok, later
	if len(bad) != 0 {
		return made, stop("The runtime payload is not what its release lists",
			fmt.Sprintf("%d files differ or are missing: %s", len(bad), strings.Join(bad[:min(len(bad), 20)], "; ")),
			"The payload is left for inspection; it is not used.", nil,
			"Check that the macOS files are those of the release (the same build), then run this step again.")
	}
	return made, nil
}

// str gives the string O has for KEY.
func str(o *pyjson.Object, key string) (string, bool) {
	v := o.Get(key)
	s, ok := v.(string)
	return s, ok
}

func readObject(path string) (*pyjson.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return nil, fmt.Errorf("%s is not a JSON object", path)
	}
	return o, nil
}

// manifestFiles reads the "files" of a payload-manifest.json: the sha256 of each file by its path.
func manifestFiles(path string) (map[string]string, error) {
	o, err := readObject(path)
	if err != nil {
		return nil, err
	}
	v := o.Get("files")
	f, ok := v.(*pyjson.Object)
	if !ok {
		return nil, fmt.Errorf("%s lists no files", path)
	}
	out := map[string]string{}
	for _, k := range f.Keys() {
		s, ok := str(f, k)
		if !ok {
			return nil, fmt.Errorf("%s: bad entry %q", path, k)
		}
		out[k] = s
	}
	return out, nil
}

type result struct {
	line  string
	bad   bool
	fatal error
	pr    *prepared
	stub  []byte
}

// makeStubs is hao-embed --stubs for the programs of the list: each stub by its file name, the manifest, and the
// log (one line per program: ok, skip or fail). Any failed program is an error and gives no stubs.
func makeStubs(ctx context.Context, rep *work.Report, a Archive, root, x86, stub, skeletons string, programs []string, dropped []byte) (map[string][]byte, []byte, []string, error) {
	tree, err := NewRoot(root, a.Cryptex)
	if err != nil {
		return nil, nil, nil, err
	}
	dropOK, err := readDropped("dropped-constraints", dropped)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("--allow-dropped-constraints: %w", err)
	}
	var libs *libraries
	if len(programs) != 0 {
		if !isFile(filepath.Join(x86, x86CacheFile)) {
			return nil, nil, nil, fmt.Errorf("no %s in %s", x86CacheFile, x86)
		}
		if libs, err = newLibraries(x86, root, tree); err != nil {
			return nil, nil, nil, err
		}
		defer libs.cache.Close()
	}
	m, err := newMaker(stub, skeletons, tree, libs, dropOK)
	if err != nil {
		return nil, nil, nil, err
	}
	if rep != nil {
		rep.PhaseOf("launchers", "programs", int64(len(programs)))
	}
	jobs := a.Jobs
	if jobs <= 0 {
		jobs = goruntime.NumCPU()
	}
	results := make([]*result, len(programs))
	var wg sync.WaitGroup
	gate := make(chan struct{}, jobs)
	seen := map[string]string{}
	for i, p := range programs {
		// A path listed twice, or a symlink to a program already listed, is one program.
		p = strings.TrimSpace(p)
		real := tree.Resolve(p)
		r := &result{}
		results[i] = r
		if first, ok := seen[real]; ok {
			r.line = fmt.Sprintf("skip\t%s\tsame file as %s", p, first)
			continue
		}
		seen[real] = p
		if err := context.Cause(ctx); err != nil {
			wg.Wait()
			return nil, nil, nil, err
		}
		// what is read from the release and the program is decided here, in the list's order; only codesign and
		// the checks of what it wrote run beside each other
		pr, why, err := m.prepare(p, real)
		switch {
		case err != nil:
			r.line, r.bad = fmt.Sprintf("fail\t%s\t%s", p, err), true
			continue
		case why != "":
			r.line = fmt.Sprintf("skip\t%s\t%s", p, why)
			continue
		}
		r.pr = pr
		gate <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-gate; wg.Done() }()
			signed, err := pr.sign(ctx)
			var f fatal
			switch {
			case errors.As(err, &f):
				r.fatal = f.error
			case err != nil:
				r.line, r.bad = fmt.Sprintf("fail\t%s\t%s", p, err), true
			default:
				r.stub = signed
			}
			if rep != nil {
				rep.Item(pr.rel)
				rep.Add(1)
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, nil, nil, err
	}
	stubs, entries := map[string][]byte{}, []any{}
	var lines, fails []string
	for _, r := range results {
		if r.fatal != nil {
			return nil, nil, nil, r.fatal
		}
		if r.stub != nil {
			pr := r.pr
			e, err := pr.entry(r.stub, libs, tree, root)
			if err != nil {
				r.line, r.bad = fmt.Sprintf("fail\t%s\t%s", pr.path, err), true
			} else {
				stubs[stubName(pr.rel)] = r.stub
				entries = append(entries, e)
				r.line = fmt.Sprintf("ok\t%s\t%s\tlinks %d", pr.path, pr.ident, len(pr.links))
				if len(pr.skipped) != 0 {
					r.line += fmt.Sprintf(" (not %d)", len(pr.skipped))
				}
				for _, b := range pr.bound {
					if b.source != "" {
						r.line += fmt.Sprintf("\tbound -%d %s", b.slot, filepath.Base(b.source))
					}
				}
				if len(pr.carried) != 0 || len(pr.dropped) != 0 {
					var c, d []string
					for _, k := range pr.carried {
						c = append(c, codesig.ConstraintSlots[k])
					}
					for _, x := range pr.dropped {
						d = append(d, x.slot)
					}
					r.line += "\tconstraints " + strings.Join(c, ",")
					if len(c) == 0 {
						r.line += "-"
					}
					if len(d) != 0 {
						r.line += " (dropped " + strings.Join(d, ",") + ")"
					}
				}
			}
		}
		lines = append(lines, r.line)
		if r.bad {
			fails = append(fails, r.line)
		}
	}
	inputs := pyjson.New()
	for _, f := range []string{"front/stub.o", "libhao.dylib", "libhao_identity.dylib"} {
		sum, err := work.HashFile(ctx, nil, filepath.Join(m.build, f), nil)
		if err != nil {
			return nil, nil, lines, err
		}
		inputs.Set(f, sum)
	}
	stubSum, err := work.HashFile(ctx, nil, stub, nil)
	if err != nil {
		return nil, nil, lines, err
	}
	var cacheUUID any
	if libs != nil {
		cacheUUID = libs.uuid
	}
	manifest := append(pyjson.Dumps(pyjson.New().Set("stub_sha256", stubSum).Set("x86_cache_uuid", cacheUUID).
		Set("inputs_sha256", inputs).Set("required", []any{"sbin/launchd", "usr/libexec/xpcproxy"}).
		Set("files", entries), 1, false), '\n')
	if len(fails) != 0 {
		return nil, manifest, lines, fmt.Errorf("%d programs got no launcher: %s", len(fails),
			strings.ReplaceAll(strings.Join(fails[:min(len(fails), 10)], "; "), "\t", " "))
	}
	return stubs, manifest, lines, nil
}

// realDir opens TOP/REL, each name through its parent's descriptor without following a link (made 0755 if missing).
// A link, something that is not a folder, or a folder somebody else could rename or replace entries in is an error.
func realDir(top, rel string) (*os.File, error) {
	fd, err := unix.Open(top, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: top, Err: err}
	}
	for _, part := range strings.Split(rel, "/") {
		if err := unix.Mkdirat(fd, part, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
			unix.Close(fd)
			return nil, &os.PathError{Op: "mkdir", Path: part, Err: err}
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: a symbolic link or not a directory", top, rel)
		}
		fd = next
		f := os.NewFile(uintptr(fd), part)
		why, err := codesig.DirUnshared(f, uint32(os.Geteuid()))
		if err != nil || why != "" {
			f.Close()
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%s/%s: %s: others could replace what is written there", top, rel, why)
		}
		// keep the descriptor without the *os.File closing it
		dup, err := unix.Dup(fd)
		f.Close()
		if err != nil {
			return nil, err
		}
		unix.CloseOnExec(dup)
		fd = dup
	}
	return os.NewFile(uintptr(fd), filepath.Join(top, rel)), nil
}

// publish writes DATA as NAME in the folder DIR: a new file created there exclusively (no link followed), renamed
// over NAME, which is replaced, never written through (a symbolic link there is replaced, not followed).
func publish(data []byte, dir *os.File, name string, mode uint32) error {
	d := int(dir.Fd())
	var tmp string
	var fd int
	for {
		var r [6]byte
		rand.Read(r[:])
		tmp = ".on-mac." + hex.EncodeToString(r[:])
		var err error
		fd, err = unix.Openat(d, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return &os.PathError{Op: "create", Path: tmp, Err: err}
		}
		break
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, err := f.Write(data)
	if err == nil {
		err = f.Chmod(os.FileMode(mode))
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = unix.Renameat(d, tmp, d, name)
	}
	if err != nil {
		unix.Unlinkat(d, tmp, 0)
	}
	return err
}

// inventory says why PAY is not exactly what its manifest lists: a file it does not list, a symbolic link or special
// file, a listed file missing (not an AOT cache: made after the first boot) or changed. It also gives how many files
// match and how many AOT caches are listed.
func inventory(ctx context.Context, rep *work.Report, pay, overlayDir string, files map[string]string) (bad []string, ok, later int, err error) {
	seen := map[string]int64{}
	sourcePath := map[string]string{}
	walkRoot := func(base string) error {
		return filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(base, p)
			if d.IsDir() || rel == "payload-manifest.json" {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			switch _, listed := files[rel]; {
			case !info.Mode().IsRegular():
				what := "not a regular file"
				if info.Mode()&fs.ModeSymlink != 0 {
					what = "a symbolic link"
				}
				bad = append(bad, rel+": "+what)
			case !listed:
				bad = append(bad, rel+": not in payload-manifest.json")
			default:
				seen[rel] = info.Size()
				sourcePath[rel] = p
			}
			return nil
		})
	}
	if err = walkRoot(pay); err != nil {
		return nil, 0, 0, err
	}
	if overlayDir != "" {
		if err = walkRoot(overlayDir); err != nil {
			return nil, 0, 0, err
		}
	}
	var total int64
	for _, n := range seen {
		total += n
	}
	var count func(int64)
	if rep != nil {
		rep.Phase("check", total)
		count = rep.Add
	}
	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, rel)
	}
	slices.Sort(names)
	sums := make([]string, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	gate := make(chan struct{}, goruntime.NumCPU())
	for i, rel := range names {
		if _, ok := seen[rel]; !ok {
			continue
		}
		gate <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-gate; wg.Done() }()
			sums[i], errs[i] = work.HashFile(ctx, nil, sourcePath[rel], count)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, 0, 0, err
	}
	for i, rel := range names {
		_, have := seen[rel]
		if strings.HasPrefix(rel, "root/usr/lib/hao/aot/") {
			later++
			if !have {
				continue
			}
		}
		switch {
		case !have:
			bad = append(bad, rel+": missing")
		case sums[i] != files[rel]:
			bad = append(bad, rel+": sha256 differs")
		default:
			ok++
		}
	}
	return bad, ok, later, nil
}
