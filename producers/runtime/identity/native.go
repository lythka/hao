package identity

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/pyjson"
)

// Every recipe that edits a native program re-signs it ad hoc, which loses the program's Apple signature, so a
// requirement such as "anchor apple" fails for it. hao-runtime's libhao_codeid answers such a failure from an
// Apple-signed reference named in /usr/lib/hao/native-identities:
//
//	<observed cdhash>  <reference cdhash>  <arch>  <reference path relative to />
//
// Only the programs in programs.txt get a row, and only when one pinned line matches the original's cdhash, the
// edited program's content digest, its entitlements and its signing policy together.

const (
	// List is the list hao-runtime reads, Record this step's record, Originals where the Apple-signed originals go.
	List      = "usr/lib/hao/native-identities"
	Record    = "System/Library/CoreServices/golden-gate-native-identities.json"
	Originals = "usr/lib/hao/originals"

	stubList = "usr/lib/hao/stub-identities"
	codesign = "/usr/bin/codesign"
	haoStub  = "hao stub (stub-identities)"
)

// The special slots of a bundle's main executable and the files of the bundle's Contents they bind.
var bundleBound = []struct {
	slot uint32
	name string
}{{1, "Info.plist"}, {3, "_CodeSignature/CodeResources"}}

// Row is one line of the list: a re-signed program and the Apple-signed original it stands for.
type Row struct {
	Path       string   // the program, relative to the System
	Observed   string   // the cdhash the kernel reports for it
	Reference  string   // the original slice's cdhash
	Arch       string   // "" for a native program (x86_64); the arm slice of a program hao runs through its stub
	Source     string   // the original's file
	Root       string   // a stub program's source root
	Bundle     []string // a stub program's bundle files, copied beside the original
	Identifier string
	Same       string // how many 64-byte pieces of the original are unchanged

	from *os.Root
}

func (r *Row) arch() string {
	if r.Arch == "" {
		return "x86_64"
	}
	return r.Arch
}

// Notes are reasons by path, in the order the paths first got one.
type Notes struct {
	Paths []string
	why   map[string]string
}

func (n *Notes) set(p, why string) {
	if n.why == nil {
		n.why = map[string]string{}
	}
	if _, ok := n.why[p]; !ok {
		n.Paths = append(n.Paths, p)
	}
	n.why[p] = why
}

// Why is the reason for a path; ok is false without one.
func (n *Notes) Why(p string) (string, bool) {
	why, ok := n.why[p]
	return why, ok
}

// under is the path of REL below the folder NAME, as Python's Path(NAME)/REL shows it: NAME is not tidied.
func under(name string, rel ...string) string {
	if t := strings.TrimRight(name, "/"); t != "" {
		name = t
	}
	return name + "/" + strings.Join(rel, "/")
}

func isFile(root *os.Root, name string) bool {
	st, err := root.Stat(name)
	return err == nil && st.Mode().IsRegular()
}

// ownFile says whether NAME is a plain file itself, not a link to one.
func ownFile(root *os.Root, name string) bool {
	st, err := root.Lstat(name)
	return err == nil && st.Mode().IsRegular()
}

func run(ctx context.Context, args ...string) (said string, err error) {
	cmd := exec.CommandContext(ctx, codesign, args...)
	var out bytes.Buffer
	cmd.Stderr = &out
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	return out.String(), err
}

// verifyObserved has codesign check the ARCH slice's signature against its bytes and gives the CDHash it reports. Not
// strict for a bundle's main executable: Apple's resource envelopes use custom omit rules, which the strict check
// accepts only for the running System.
func verifyObserved(ctx context.Context, file, arch string, strict bool) (ok bool, why, cdhash string, err error) {
	mode := "--strict"
	if !strict {
		mode = "--no-strict"
	}
	said, runErr := run(ctx, "--verify", mode, "--arch", arch, file)
	if ctx.Err() != nil {
		return false, "", "", runErr
	}
	if runErr != nil {
		return false, strings.TrimSpace(said), "", nil
	}
	said, runErr = run(ctx, "-dvvv", "--arch", arch, file)
	if ctx.Err() != nil {
		return false, "", "", runErr
	}
	cdhash = "None"
	for _, line := range strings.FieldsFunc(said, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if v, found := strings.CutPrefix(line, "CDHash="); found {
			cdhash = strings.TrimSpace(v)
			break
		}
	}
	return true, "", cdhash, nil
}

// verifyApple says whether the ARCH slice passes "anchor apple". An arm slice's original is a bundle's main executable
// kept with only the two files its signature binds: its resources are not there to check.
func verifyApple(ctx context.Context, file, arch string) (bool, string, error) {
	args := []string{"--verify", "--arch", arch, "-R=anchor apple"}
	if arch != "x86_64" {
		args = append(args, "--ignore-resources")
	}
	said, err := run(ctx, append(args, file)...)
	if ctx.Err() != nil {
		return false, "", err
	}
	return err == nil, strings.TrimSpace(said), nil
}

func listedStubs(sys *os.Root) map[string]bool {
	out := map[string]bool{}
	if !isFile(sys, stubList) {
		return out
	}
	b, err := sys.ReadFile(stubList)
	if err != nil {
		return out
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if f := strings.FieldsFunc(line, pySpace); len(f) > 0 && !strings.HasPrefix(line, "#") {
			out[strings.ToLower(f[0])] = true
		}
	}
	return out
}

func pySpace(r rune) bool {
	return r == ' ' || r >= '\t' && r <= '\r' || r >= 0x1c && r <= 0x1f || r == 0x85 || r == 0xa0
}

// walked counts what the walk did, for the log.
type walked struct{ entries, executables int }

// candidates calls FN for the executables of the System whose x86_64 slice is an ad hoc signed MH_EXECUTE, in the
// order Python's os.walk gives them: a folder's files by name, then its folders by name. The originals this step
// installs are not looked at, and no link is followed. Directories are walked and Mach-O headers scanned in parallel
// via openat across up to 8 workers, then emitted in exact os.walk order.
func candidates(ctx context.Context, rep *work.Report, sys *os.Root, fn func(rel string, sig *signature, at found) error) (walked, error) {
	if rep != nil {
		rep.PhaseOf("Reading the programs' signatures", "programs", 0)
	}
	top, err := sys.Open(".")
	if err != nil {
		return walked{}, nil
	}
	type hit struct {
		rel string
		at  found
	}
	type dirNode struct {
		entries     int
		executables int
		hits        []hit
		children    []*dirNode
	}
	walkCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) {
		if err == nil {
			return
		}
		errOnce.Do(func() {
			firstErr = err
			cancel(err)
		})
	}
	workers := min(runtime.GOMAXPROCS(0), 8)
	sem := make(chan struct{}, max(workers-1, 0))
	var wg sync.WaitGroup

	var walk func(dir *os.File, relDir string) (*dirNode, error)
	walk = func(dir *os.File, relDir string) (*dirNode, error) {
		defer dir.Close()
		if err := context.Cause(walkCtx); err != nil {
			return nil, err
		}
		names, err := dir.Readdirnames(-1)
		if err != nil {
			return &dirNode{}, nil
		}
		dirFd := int(dir.Fd())
		var dirs []string
		var files int
		var execs []string
		for _, name := range names {
			if err := context.Cause(walkCtx); err != nil {
				return nil, err
			}
			rel := name
			if relDir != "." {
				rel = relDir + "/" + name
			}
			var st unix.Stat_t
			if err := unix.Fstatat(dirFd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				files++
				continue
			}
			switch st.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				if rel != Originals {
					dirs = append(dirs, name)
				}
			case unix.S_IFLNK:
				if target, err := sys.Stat(rel); err != nil || !target.IsDir() {
					files++
				}
			default:
				files++
				if st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&0o111 != 0 && st.Size >= 4096 {
					execs = append(execs, name)
				}
			}
		}
		slices.Sort(dirs)
		slices.Sort(execs)
		node := &dirNode{
			entries:     len(dirs) + files,
			executables: len(execs),
			children:    make([]*dirNode, len(dirs)),
		}
		for _, name := range execs {
			if err := context.Cause(walkCtx); err != nil {
				return nil, err
			}
			if rep != nil {
				rep.Add(1)
			}
			rel := name
			if relDir != "." {
				rel = relDir + "/" + name
			}
			at := x8664Signature(sys, rel)
			if at.sig != nil && at.sig.filetype == 2 && at.sig.adhoc {
				node.hits = append(node.hits, hit{rel: rel, at: at})
			}
		}
		for i, sub := range dirs {
			if err := context.Cause(walkCtx); err != nil {
				return nil, err
			}
			subRel := sub
			if relDir != "." {
				subRel = relDir + "/" + sub
			}
			fd, err := unix.Openat(dirFd, sub, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				continue
			}
			child := os.NewFile(uintptr(fd), sub)
			select {
			case sem <- struct{}{}:
				wg.Add(1)
				go func(idx int, f *os.File, r string) {
					defer wg.Done()
					defer func() { <-sem }()
					cn, err := walk(f, r)
					if err != nil {
						fail(err)
						return
					}
					node.children[idx] = cn
				}(i, child, subRel)
			default:
				cn, err := walk(child, subRel)
				if err != nil {
					return nil, err
				}
				node.children[i] = cn
			}
		}
		return node, nil
	}

	rootNode, err := walk(top, ".")
	if err != nil {
		fail(err)
	}
	wg.Wait()
	if firstErr != nil {
		return walked{}, firstErr
	}
	if err := context.Cause(ctx); err != nil {
		return walked{}, err
	}
	var count walked
	var emit func(n *dirNode) error
	emit = func(n *dirNode) error {
		if n == nil {
			return nil
		}
		count.entries += n.entries
		count.executables += n.executables
		for _, h := range n.hits {
			if err := fn(h.rel, h.at.sig, h.at); err != nil {
				return err
			}
		}
		for _, ch := range n.children {
			if err := emit(ch); err != nil {
				return err
			}
		}
		return nil
	}
	err = emit(rootNode)
	return count, err
}

func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	return quote + strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\t", `\t`, "\r", `\r`, quote, `\`+quote).Replace(s) + quote
}

func pyStrings(v []string) string {
	if len(v) == 0 {
		return "none"
	}
	parts := make([]string, len(v))
	for i, s := range v {
		parts[i] = pyRepr(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func pyLibs(v []lib) string {
	if len(v) == 0 {
		return "none"
	}
	parts := make([]string, len(v))
	for i, l := range v {
		parts[i] = fmt.Sprintf("(%d, %s)", l.cmd, pyRepr(l.path))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func (b build) String() string {
	return fmt.Sprintf("(%s, %s, %s, %s)", pyRepr(b.ref), pyRepr(b.digest), pyRepr(b.ents), pyRepr(b.policy))
}

// less gives the libraries of A that B does not have, each as often as A has it more (a multiset difference).
func less(a, b []lib) []lib {
	left := map[lib]int{}
	for _, l := range b {
		left[l]++
	}
	var out []lib
	for _, l := range a {
		if left[l] > 0 {
			left[l]--
		} else {
			out = append(out, l)
		}
	}
	return out
}

const (
	isRow = iota
	isRefused
	isSkipped
)

// stubProgram decides about a program programs.txt lists with @ARCH: an edited arm slice that hao runs through the
// file's x86_64 stub (signed ad hoc, not in stub-identities). The row's observed cdhash is the stub's (what the kernel
// reports); its reference is the Apple-signed ARCH slice of the original at the same path in a source root, copied
// with the bundle files its signature binds. The edited slice must be the pinned line's, verify against its bytes, be
// the same program, bind the same Info.plist and resource seal as the original, and be the slice the stub's
// __hao_slice record names.
func stubProgram(ctx context.Context, sys *os.Root, rel string, sig *signature, sources []*os.Root, want *program) (outcome int, row *Row, why string, err error) {
	refused := func(format string, a ...any) (int, *Row, string, error) {
		return isRefused, nil, fmt.Sprintf(format, a...), nil
	}
	arch := want.arch
	file := under(sys.Name(), rel)
	data, err := sys.ReadFile(rel)
	if err != nil {
		return 0, nil, "", err
	}
	offset, size, ok := archSlice(data, arch)
	if !ok {
		return refused("listed with @%s but has no %s slice", arch, arch)
	}
	observed := sub(data, offset, offset+size)
	osig := sliceSignature(spanOf(data, offset, size))
	if osig == nil || !osig.adhoc {
		return refused("its %s slice is not signed ad hoc (the stub is not hao's own, yet its slice is unedited)", arch)
	}
	stub, err := sliceBytes(sys, rel, x8664Signature(sys, rel))
	if err != nil {
		return 0, nil, "", err
	}
	record, recordErr := sliceRecord(stub)
	hash, _ := hex.DecodeString(osig.cdhash)
	if recordErr != nil || !bytes.Equal(record, slices.Concat(sliceMagic, []byte{1, 2, 0, 0}, hash)) {
		return refused("its x86_64 stub does not name its %s slice (__TEXT,__hao_slice)", arch)
	}
	if osig.identifier != sig.identifier {
		return refused("the stub (%s) and the %s slice (%s) differ in identifier", sig.shown(), arch, osig.shown())
	}
	contents, ok := contentsOf(rel)
	if !ok {
		return refused("not a bundle's main executable")
	}
	var reasons []string
	for _, source := range sources {
		if !ownFile(source, rel) {
			continue
		}
		original := under(source.Name(), rel)
		odata, err := source.ReadFile(rel)
		if err != nil {
			return 0, nil, "", err
		}
		var ref *signature
		ooffset, osize, ok := archSlice(odata, arch)
		if ok {
			ref = sliceSignature(spanOf(odata, ooffset, osize))
		}
		if ref == nil {
			reasons = append(reasons, fmt.Sprintf("%s: no signed %s slice", source.Name(), arch))
			continue
		}
		if ref.adhoc || ref.identifier != osig.identifier {
			reasons = append(reasons, fmt.Sprintf("%s: not Apple-signed, or another identifier", source.Name()))
			continue
		}
		reference := sub(odata, ooffset, ooffset+osize)
		same, measure, err := sameProgram(observed, reference, ref.limit)
		if err != nil {
			return refused("its %s slice cannot be compared with %s: %s", arch, original, err)
		}
		if !same {
			reasons = append(reasons, fmt.Sprintf("%s: another program (%s code blocks unchanged)", source.Name(), measure))
			continue
		}
		if !slices.Contains(want.refs(), ref.cdhash) {
			return refused("its original %s has cdhash %s, not one programs.txt pins (%s)", original, ref.cdhash, strings.Join(want.refs(), ", "))
		}
		for _, a := range []string{"x86_64", arch} {
			ok, why, shown, err := verifyObserved(ctx, file, a, false)
			if err != nil {
				return 0, nil, "", err
			}
			if !ok {
				return refused("its %s signature does not verify against its bytes: %s", a, why)
			}
			expect := osig.cdhash
			if a == "x86_64" {
				expect = sig.cdhash
			}
			if shown != expect {
				return refused("codesign reports %s for its %s slice", shown, a)
			}
		}
		p, err := signatureProfile(observed, 14, 3)
		var digest string
		var special [2]map[uint32][]byte
		if err == nil {
			digest, err = contentDigest(observed)
		}
		if err == nil {
			special[0], err = specialSlots(observed)
		}
		if err == nil {
			special[1], err = specialSlots(reference)
		}
		if err != nil {
			return refused("its %s signature is not the plain ad hoc one this accepts: %s", arch, err)
		}
		seen := build{ref.cdhash, digest, p.entitlements, p.policy}
		for _, b := range bundleBound {
			name := contents + "/" + b.name
			ours, errOurs := sys.ReadFile(name)
			theirs, errTheirs := source.ReadFile(name)
			if special[0][b.slot] == nil || !bytes.Equal(special[0][b.slot], special[1][b.slot]) || !isFile(sys, name) || errOurs != nil ||
				work.SHA256(ours) != hex.EncodeToString(special[0][b.slot]) || !isFile(source, name) || errTheirs != nil || !bytes.Equal(theirs, ours) {
				return refused("special slot -%d does not bind the original's %s, as Apple's signature does", b.slot, b.name)
			}
		}
		at, errAt := signatureCommand(observed)
		refAt, errRef := signatureCommand(reference)
		if errAt != nil || errRef != nil {
			return refused("its %s signature is not the plain ad hoc one this accepts: %s", arch, errors.Join(errAt, errRef))
		}
		moved := int64(le.Uint32(observed[at+8:])) - int64(le.Uint32(reference[refAt+8:]))
		if problem := slackProblem(p, reference, moved); problem != "" {
			return refused("%s", problem)
		}
		if !slices.Contains(want.builds, seen) {
			return refused("(original, content digest, entitlements, signature policy) = %s is not a line programs.txt pins (%s)", seen, want.recipe)
		}
		have, errHave := dylibs(observed)
		had, errHad := dylibs(reference)
		if errHave != nil || errHad != nil || !slices.Equal(have, had) {
			return refused("its libraries differ from %s's", original)
		}
		row := &Row{Path: rel, Observed: sig.cdhash, Reference: ref.cdhash, Arch: arch, Source: original, Root: source.Name(), Identifier: sig.shown(), Same: measure, from: source}
		for _, b := range bundleBound {
			row.Bundle = append(row.Bundle, contents+"/"+b.name)
		}
		return isRow, row, "", nil
	}
	if len(reasons) == 0 {
		return isSkipped, nil, "no original at this path in any source", nil
	}
	return isSkipped, nil, strings.Join(reasons, "; "), nil
}

// Found is what a scan decided: the rows, the ad hoc programs without one and why, and the programs that stop the
// step (they would match an original but are not listed, or differ from their pinned line).
type Found struct {
	Rows             []Row
	Skipped, Refused Notes

	walk walked
}

// scan walks the System SYS and decides about every ad hoc signed program, with the originals of SOURCES in their order.
func scan(ctx context.Context, rep *work.Report, sys *os.Root, sources []*os.Root, listed []*program) (*Found, error) {
	out := &Found{}
	stubs := listedStubs(sys)
	// a line whose inserted libraries are not installed belongs to a recipe this set leaves out: it does not apply
	var programs []*program
	byPath := map[string]*program{}
	for _, p := range listed {
		installed := true
		for _, l := range p.libs {
			installed = installed && isFile(sys, strings.TrimLeft(l, "/"))
		}
		if len(p.libs) > 0 && !installed {
			out.Skipped.set(p.path, fmt.Sprintf("its recipe (%s) is not in this set: %s not installed", p.recipe, strings.Join(p.libs, ", ")))
			continue
		}
		programs, byPath[p.path] = append(programs, p), p
	}
	enrolled := map[string]bool{}
	var err error
	out.walk, err = candidates(ctx, rep, sys, func(rel string, sig *signature, at found) error {
		if stubs[sig.cdhash] {
			out.Skipped.set(rel, haoStub)
			return nil
		}
		want := byPath[rel]
		if want != nil && want.arch != "" {
			outcome, row, why, err := stubProgram(ctx, sys, rel, sig, sources, want)
			if err != nil {
				return err
			}
			switch outcome {
			case isRow:
				out.Rows, enrolled[rel] = append(out.Rows, *row), true
			case isRefused:
				out.Refused.set(rel, why)
			default:
				out.Skipped.set(rel, why)
			}
			return nil
		}
		var reasons []string
		for _, source := range sources {
			if !ownFile(source, rel) {
				continue
			}
			original := under(source.Name(), rel)
			refAt := x8664Signature(source, rel)
			ref := refAt.sig
			switch {
			case ref == nil:
				reasons = append(reasons, source.Name()+": no signed x86_64 slice")
				continue
			case ref.adhoc:
				reasons = append(reasons, source.Name()+": not Apple-signed")
				continue
			case ref.identifier != sig.identifier:
				reasons = append(reasons, fmt.Sprintf("%s: identifier %s != %s", source.Name(), ref.shown(), sig.shown()))
				continue
			case ref.cdhash == sig.cdhash:
				reasons = append(reasons, source.Name()+": same cdhash")
				continue
			}
			observed, err := sliceBytes(sys, rel, at)
			if err != nil {
				return err
			}
			reference, err := sliceBytes(source, rel, refAt)
			if err != nil {
				return err
			}
			same, measure, err := sameProgram(observed, reference, ref.limit)
			if err != nil {
				return err
			}
			if !same {
				reasons = append(reasons, fmt.Sprintf("%s: another program (%s code blocks unchanged)", source.Name(), measure))
				continue
			}
			if want == nil {
				out.Refused.set(rel, fmt.Sprintf("matches %s (%s unchanged) but is not in programs.txt", original, measure))
				return nil
			}
			if !slices.Contains(want.refs(), ref.cdhash) {
				out.Refused.set(rel, fmt.Sprintf("its original %s has cdhash %s, not one programs.txt pins (%s)", original, ref.cdhash, strings.Join(want.refs(), ", ")))
				return nil
			}
			ok, why, shown, err := verifyObserved(ctx, under(sys.Name(), rel), "x86_64", true)
			if err != nil {
				return err
			}
			if !ok {
				out.Refused.set(rel, "its own signature does not verify against its bytes: "+why)
				return nil
			}
			p, err := signatureProfile(observed, 12)
			var digest string
			var have, had []lib
			if err == nil {
				digest, err = contentDigest(observed)
			}
			if err == nil {
				have, err = dylibs(observed)
			}
			if err == nil {
				had, err = dylibs(reference)
			}
			if err != nil {
				out.Refused.set(rel, fmt.Sprintf("its signature is not the plain ad hoc one this accepts: %s", err))
				return nil
			}
			seen := build{ref.cdhash, digest, p.entitlements, p.policy}
			if p.cdhash != sig.cdhash || sig.cdhash != shown || p.identifier != sig.identifier {
				out.Refused.set(rel, fmt.Sprintf("its CodeDirectory is ambiguous: parsed %s, selected %s, codesign reports %s", p.cdhash, sig.cdhash, shown))
				return nil
			}
			if problem := slackProblem(p, reference, 0); problem != "" {
				out.Refused.set(rel, problem)
				return nil
			}
			if !slices.Contains(want.builds, seen) {
				out.Refused.set(rel, fmt.Sprintf("(original, content digest, entitlements, signature policy) = %s is not a line programs.txt pins (%s)", seen, want.recipe))
				return nil
			}
			added, removed := less(have, had), less(had, have)
			var allowed []lib
			for _, l := range want.libs {
				allowed = append(allowed, lib{0xc, l})
			}
			slices.SortFunc(added, compareLibs)
			slices.SortFunc(removed, compareLibs)
			if len(removed) > 0 || !slices.Equal(added, allowed) {
				out.Refused.set(rel, fmt.Sprintf("its libraries differ from %s: adds %s, removes %s; programs.txt allows %s (%s)",
					original, pyLibs(slices.Compact(added)), pyLibs(slices.Compact(removed)), pyStrings(want.libs), want.recipe))
				return nil
			}
			out.Rows, enrolled[rel] = append(out.Rows, Row{Path: rel, Observed: sig.cdhash, Reference: ref.cdhash, Source: original, Identifier: sig.shown(), Same: measure, from: source}), true
			return nil
		}
		if len(reasons) == 0 {
			out.Skipped.set(rel, "no original at this path in any source")
		} else {
			out.Skipped.set(rel, strings.Join(reasons, "; "))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// a listed program that its recipe re-signed must get its row: any other outcome fails, never a silent omission
	for _, p := range programs {
		_, refused := out.Refused.Why(p.path)
		if enrolled[p.path] || refused || !isFile(sys, p.path) {
			continue
		}
		skipped, wasSkipped := out.Skipped.Why(p.path)
		if p.arch != "" && skipped == haoStub {
			continue // not edited in this set: hao's own list answers for its stub
		}
		at := x8664Signature(sys, p.path)
		apple := at.ok && at.sig != nil && !at.sig.adhoc
		if apple {
			if apple, _, err = verifyApple(ctx, under(sys.Name(), p.path), "x86_64"); err != nil {
				return nil, err
			}
		}
		if !apple {
			if !wasSkipped {
				skipped = "its x86_64 slice or signature is unreadable"
			}
			out.Refused.set(p.path, "listed but not enrolled, and not an Apple-signed program either: "+skipped)
		}
	}
	return out, nil
}

// Scan decides about the System's ad hoc signed programs without writing anything.
func Scan(ctx context.Context, rep *work.Report, sys *os.Root, sources ...*os.Root) (*Found, error) {
	listed, err := loadPrograms(programsText)
	if err != nil {
		return nil, err
	}
	return scan(ctx, rep, sys, sources, listed)
}

type owner struct{ uid, gid int }

func nothing(format string, a ...any) error {
	text := fmt.Sprintf(format, a...)
	return &work.Stop{What: "The programs' Apple identities were not recorded", Why: text,
		Left: "the list of identities is not written; originals copied before this may be under /usr/lib/hao/originals",
		Do:   []string{"Build the image again from the files this release names"}, Err: errors.New(text)}
}

// realFolders makes FOLDER under the System where missing (0755, OWNER). Every existing part must be a directory,
// never a link, so nothing written below it lands elsewhere.
func realFolders(sys *os.Root, folder string, who owner) error {
	part := ""
	for name := range strings.SplitSeq(folder, "/") {
		part = path.Join(part, name)
		info, err := sys.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			if err = sys.Mkdir(part, 0o755); err != nil {
				return err
			}
			if err = sys.Lchown(part, who.uid, who.gid); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return nothing("native-identities: %s is not a directory (a link or a file); nothing written", under(sys.Name(), part))
		}
	}
	return nil
}

// writeNew writes DATA as NAME (0644, OWNER), never through a link or into a file with other names.
func writeNew(sys *os.Root, name string, data []byte, who owner) error {
	full := under(sys.Name(), name)
	if st, err := sys.Lstat(name); err == nil && st.Mode()&fs.ModeSymlink != 0 {
		return nothing("native-identities: %s is a link; nothing written", full)
	}
	f, err := sys.OpenFile(name, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o644) // truncated only once checked
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nothing("native-identities: %s is not a plain file of its own; nothing written", full)
	}
	if err = f.Truncate(0); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Chown(who.uid, who.gid); err != nil {
		return err
	}
	if err = f.Chmod(0o644); err != nil {
		return err
	}
	return f.Close()
}

// Installed is what Install did.
type Installed struct {
	Found  *Found
	Record []byte   // the record as written
	Lines  []string // what the Python printed, without its times
}

func install(ctx context.Context, rep *work.Report, sys *os.Root, sources []*os.Root, who owner, listed []*program) (*Found, []byte, error) {
	names := make([]string, len(sources))
	for i, s := range sources {
		names[i] = s.Name()
	}
	return installTo(ctx, rep, sys, sys, sources, names, who, listed)
}

func installTo(ctx context.Context, rep *work.Report, sysIn, stageOut *os.Root, sources []*os.Root, sourceNames []string, who owner, listed []*program) (*Found, []byte, error) {
	got, err := scan(ctx, rep, sysIn, sources, listed)
	if err != nil {
		return nil, nil, err
	}
	if len(got.Refused.Paths) > 0 {
		lines := []string{"native-identities: refused (no Apple identity without a programs.txt line):"}
		for _, p := range slices.Sorted(slices.Values(got.Refused.Paths)) {
			why, _ := got.Refused.Why(p)
			lines = append(lines, "  "+p+": "+why)
		}
		text := strings.Join(lines, "\n")
		return got, nil, &work.Stop{What: "A changed program has no reviewed line that gives it Apple's identity", Why: text,
			Left: "nothing was written", Do: []string{"Build with the set and the files this release names"}, Err: errors.New(text)}
	}
	if err = realFolders(stageOut, "usr/lib/hao", who); err != nil {
		return got, nil, err
	}
	for i := range got.Rows {
		row := &got.Rows[i]
		if err = context.Cause(ctx); err != nil {
			return got, nil, err
		}
		copyAt := Originals + "/" + row.Path
		for _, rel := range row.Bundle { // the files the original's signature binds, beside it
			data, err := row.from.ReadFile(rel)
			if err != nil {
				return got, nil, err
			}
			if err = realFolders(stageOut, path.Dir(Originals+"/"+rel), who); err != nil {
				return got, nil, err
			}
			if err = writeNew(stageOut, Originals+"/"+rel, data, who); err != nil {
				return got, nil, err
			}
		}
		data, err := row.from.ReadFile(row.Path)
		if err != nil {
			return got, nil, err
		}
		if err = realFolders(stageOut, path.Dir(copyAt), who); err != nil {
			return got, nil, err
		}
		if err = writeNew(stageOut, copyAt, data, who); err != nil {
			return got, nil, err
		}
		ok, why, err := verifyApple(ctx, under(stageOut.Name(), copyAt), row.arch())
		if err != nil || !ok {
			stageOut.Remove(copyAt)
			if err != nil {
				return got, nil, err
			}
			return got, nil, nothing("native-identities: the original of %s fails anchor apple: %s", row.Path, why)
		}
	}
	text := []string{"# native-identities: programs this image re-signed ad hoc -> their Apple-signed originals",
		"# (golden-gate-native-identities; hao-runtime include/hao/idlist.h). Generated; do not edit."}
	for _, r := range got.Rows {
		text = append(text, fmt.Sprintf("%s  %s  %s  %s/%s", r.Observed, r.Reference, r.arch(), Originals, r.Path))
	}
	list := []byte(strings.Join(text, "\n") + "\n")
	if err = writeNew(stageOut, List, list, who); err != nil {
		return got, nil, err
	}
	back, err := stageOut.ReadFile(List)
	if err != nil {
		return got, nil, err
	}
	return got, recordJSON(got, sourceNames, work.SHA256(back)), nil
}

func (r *Row) object() *pyjson.Object {
	o := pyjson.New().Set("path", r.Path).Set("observed", r.Observed).Set("reference", r.Reference)
	if r.Arch != "" {
		return o.Set("arch", r.Arch).Set("source", r.Source).Set("root", r.Root).Set("bundle", r.Bundle).
			Set("identifier", r.Identifier).Set("same", r.Same)
	}
	return o.Set("source", r.Source).Set("identifier", r.Identifier).Set("same", r.Same)
}

func (n *Notes) object() *pyjson.Object {
	o := pyjson.New()
	for _, p := range n.Paths {
		o.Set(p, n.why[p])
	}
	return o
}

func (f *Found) rows() []any {
	rows := []any{}
	for i := range f.Rows {
		rows = append(rows, f.Rows[i].object())
	}
	return rows
}

// JSON is what the Python's scan prints: the rows, what was skipped and what is refused.
func (f *Found) JSON() []byte {
	return append(pyjson.Dumps(pyjson.New().Set("rows", f.rows()).Set("skipped", f.Skipped.object()).Set("refused", f.Refused.object()), 2, false), '\n')
}

// recordJSON writes the record as Python's json.dumps(record, indent=2) does.
func recordJSON(got *Found, sourceNames []string, listSum string) []byte {
	names := []any{}
	for _, n := range sourceNames {
		names = append(names, n)
	}
	return append(pyjson.Dumps(pyjson.New().Set("list", List).Set("rows", got.rows()).Set("skipped", got.Skipped.object()).
		Set("sources", names).Set("list_sha256", listSum), 2, false), '\n')
}

// Install copies the Apple-signed original of every program the image re-signed ad hoc under usr/lib/hao/originals of
// the System SYS, checks each copy against "anchor apple", and writes the list and the record: at RECORD when it is
// not empty, else inside SYS. SOURCES are the roots that hold the originals, in order: the build's pristine System,
// then Tahoe's native donors. A program that would match an original but has no line in programs.txt, or differs from
// its pinned line, stops it before anything is written.
func Install(ctx context.Context, rep *work.Report, sys *os.Root, record string, sources ...*os.Root) (*Installed, error) {
	listed, err := loadPrograms(programsText)
	if err != nil {
		return nil, err
	}
	got, text, err := install(ctx, rep, sys, sources, owner{0, 0}, listed)
	if err != nil {
		return nil, err
	}
	if record == "" { // inside the image: only through real folders, never through a link
		who := owner{os.Getuid(), os.Getgid()}
		if err = realFolders(sys, path.Dir(Record), who); err != nil {
			return nil, err
		}
		if err = writeNew(sys, Record, text, who); err != nil {
			return nil, err
		}
	} else {
		if err = os.WriteFile(record, text, 0o644); err != nil {
			return nil, err
		}
		if err = os.Chmod(record, 0o644); err != nil {
			return nil, err
		}
	}
	done := &Installed{Found: got, Record: text}
	done.Lines = append(done.Lines, fmt.Sprintf("native-identities: walk (%d entries, %d executables' headers read)", got.walk.entries, got.walk.executables))
	for _, r := range got.Rows {
		done.Lines = append(done.Lines, fmt.Sprintf("native identity: %s %s -> %s (%s unchanged)", r.Path, r.Observed, r.Reference, r.Same))
	}
	done.Lines = append(done.Lines, fmt.Sprintf("native-identities: %d rows, %d ad hoc programs without one", len(got.Rows), len(got.Skipped.Paths)))
	return done, nil
}
