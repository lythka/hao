package runtime

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// Which of a program's libraries its stub loads natively at launch (hao-embed X86Libraries, native_deps). A filled
// skeleton already holds the result (the linker put the libraries' names in it), so nothing here decides a stub's
// bytes; it is kept because a library that cannot be read refuses its program, and for the record of each stub.

const (
	x86CacheFile = "dyld_shared_cache_x86_64"
	libCXX       = "/usr/lib/libc++.1.dylib"
	cfPath       = "/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation"
	maxDepDepth  = 16
)

// Protected storage: where every file and folder dyld goes through to load a library into a stub at launch, before
// hao sets CS_REQUIRE_LV, must be: the sealed system volume (these trees, less its firmlinks to the data volume) and
// the OS and App cryptexes. Paths are compared without regard to case, on their on-disk spelling.
var (
	protectedTrees   = []string{"/System/", "/usr/", "/bin/", "/sbin/"}
	protectedTops    = []string{"/System", "/usr", "/bin", "/sbin"}
	unsealedTrees    = []string{"/System/Volumes/"}
	sealedMounts     = []string{"/System/Volumes/Preboot/Cryptexes/OS/", "/System/Volumes/Preboot/Cryptexes/App/"}
	defaultFirmlinks = []string{"/AppleInternal", "/Applications", "/Library", "/System/Library/Caches", "/System/Library/Assets",
		"/System/Library/PreinstalledAssets", "/System/Library/AssetsV2", "/System/Library/PreinstalledAssetsV2",
		"/System/Library/CoreServices/CoreTypes.bundle/Contents/Library", "/System/Library/Speech", "/Users",
		"/Volumes", "/cores", "/opt", "/pkg", "/private", "/usr/local", "/usr/libexec/cups", "/usr/share/snmp"}
)

// fold gives P as a case-insensitive APFS volume compares names.
func fold(p string) string { return cases.Fold().String(norm.NFD.String(p)) }

type rpath struct{ path, owner string }

type closureKey struct {
	exe, real  string
	sub        uint32
	sum        [32]byte
	rpaths     string
	restricted bool
}

type x86Slice struct {
	sub  uint32
	mo   []byte
	okay bool
}

type libraries struct {
	root      string
	tree      *Root
	cache     *codesig.Cache
	ids       map[string]string
	uuid      string
	osVersion *uint32
	firmlinks []string
	disk      map[string]string
	dirs      map[string]dirNames
	closures  map[closureKey]string
}

func newLibraries(cacheDir, root string, tree *Root) (*libraries, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	cache, err := codesig.OpenCache(filepath.Join(cacheDir, x86CacheFile))
	if err != nil {
		return nil, err
	}
	x := &libraries{root: abs, tree: tree, cache: cache, ids: cache.IDs(), uuid: cache.UUID, firmlinks: defaultFirmlinks,
		disk: map[string]string{}, dirs: map[string]dirNames{}, closures: map[closureKey]string{}}
	// the image's OS version as LC_BUILD_VERSION encodes it (X.Y.Z: X<<16 | Y<<8 | Z); nil if unknown
	if data, err := os.ReadFile(filepath.Join(abs, "System/Library/CoreServices/SystemVersion.plist")); err == nil {
		if v, err := codesig.ReadPlist(data); err == nil {
			if d, ok := v.(map[string]any); ok {
				if s, ok := d["ProductVersion"].(string); ok {
					n := []uint32{}
					good := true
					for _, p := range strings.Split(s, ".") {
						i, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64)
						good = good && err == nil
						n = append(n, uint32(i))
					}
					if good {
						n = append(n, 0, 0)
						v := n[0]<<16 | n[1]<<8 | n[2]
						x.osVersion = &v
					}
				}
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(abs, "usr/share/firmlinks")); err == nil {
		var links []string
		for _, l := range strings.SplitAfter(string(data), "\n") {
			if strings.HasPrefix(l, "/") {
				first, _, _ := strings.Cut(l, "\t")
				links = append(links, first)
			}
		}
		if len(links) != 0 {
			x.firmlinks = links
		}
	}
	return x, nil
}

type dirNames struct {
	byFold map[string]string
	exact  map[string]bool
}

// spelling gives NAME as the folder PARENT (a host path) spells it on disk, or NAME if PARENT has no such entry.
func (x *libraries) spelling(parent, name string) string {
	names, ok := x.dirs[parent]
	if !ok {
		names = dirNames{map[string]string{}, map[string]bool{}}
		if entries, err := os.ReadDir(parent); err == nil {
			for _, e := range entries {
				names.byFold[fold(e.Name())] = e.Name()
			}
			for _, n := range names.byFold {
				names.exact[n] = true
			}
		}
		x.dirs[parent] = names
	}
	if names.exact[name] {
		return name
	}
	if n, ok := names.byFold[fold(name)]; ok {
		return n
	}
	return name
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, fold(p)) {
			return true
		}
	}
	return false
}

// protectedOS reports whether OP (an OS path as spelled on disk, links resolved up to it) is in protected storage,
// or is a folder dyld passes on the way to a sealed mount.
func (x *libraries) protectedOS(op string) bool {
	f := fold(op)
	for _, t := range protectedTops {
		if f == fold(t) {
			return true
		}
	}
	for _, m := range sealedMounts {
		if strings.HasPrefix(fold(m), f+"/") {
			return true
		}
	}
	for _, m := range sealedMounts {
		if strings.HasPrefix(f, fold(m)) || f == fold(m[:len(m)-1]) {
			return true
		}
	}
	if !hasAnyPrefix(f, protectedTrees) || hasAnyPrefix(f, unsealedTrees) {
		return false
	}
	for _, fl := range x.firmlinks {
		if f == fold(fl) || strings.HasPrefix(f, fold(fl)+"/") {
			return false
		}
	}
	return true
}

// walk resolves OP as the running system resolves it (every symbolic link followed, an absolute target under ROOT,
// each name in its on-disk spelling) when every path dyld goes through on the way is in protected storage; else it
// gives the first one that is not. A file that does not exist is judged by its path.
func (x *libraries) walk(op string) (real, why string) {
	var todo, done []string
	for _, c := range strings.Split(op, "/") {
		if c != "" {
			todo = append(todo, c)
		}
	}
	hops := 0
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		if c == "." {
			continue
		}
		if c == ".." {
			if len(done) > 0 {
				done = done[:len(done)-1]
			}
			continue
		}
		parent := x.tree.Host(path.Join(append([]string{x.root}, done...)...))
		c = x.spelling(parent, c)
		cur := "/" + strings.Join(append(done[:len(done):len(done)], c), "/")
		if !x.protectedOS(cur) {
			return "", cur
		}
		host := path.Join(parent, c)
		if isLink(host) {
			hops++
			if hops > 32 {
				return "", cur + " (too many links)"
			}
			t, err := os.Readlink(host)
			if err != nil {
				return "", cur + " (a link that cannot be read)"
			}
			var parts []string
			for _, p := range strings.Split(t, "/") {
				if p != "" {
					parts = append(parts, p)
				}
			}
			todo = append(parts, todo...)
			if strings.HasPrefix(t, "/") {
				done = nil
			}
			continue
		}
		done = append(done[:len(done):len(done)], c)
	}
	return "/" + strings.Join(done, "/"), ""
}

// search gives the OS paths dyld tries, in order, for NAME loaded by LOADER in a process whose main executable is
// EXE, with the rpath stack RPATHS.
func search(name, loader, exe string, rpaths []rpath, restricted bool) []string {
	expand := func(p, owner string) (string, bool) {
		if p == "@executable_path" || strings.HasPrefix(p, "@executable_path/") {
			return pyDir(exe) + p[len("@executable_path"):], true
		}
		if p == "@loader_path" || strings.HasPrefix(p, "@loader_path/") {
			return pyDir(owner) + p[len("@loader_path"):], true
		}
		return p, strings.HasPrefix(p, "/")
	}
	var out []string
	if strings.HasPrefix(name, "@rpath/") {
		for _, r := range rpaths {
			if b, ok := expand(r.path, r.owner); ok {
				out = append(out, b+"/"+name[len("@rpath/"):])
			}
		}
	} else if p, ok := expand(name, loader); ok {
		out = append(out, p)
	}
	return append(out, fallback(name, restricted)...)
}

// pyDir is os.path.dirname: what is before the last slash, without its trailing slashes (unless it is all slashes).
func pyDir(p string) string {
	i := strings.LastIndex(p, "/") + 1
	head := p[:i]
	if head != "" && head != strings.Repeat("/", len(head)) {
		head = strings.TrimRight(head, "/")
	}
	return head
}

// fallback gives the paths dyld tries when NAME is not loaded from its own: the default framework or library
// fallback paths; in a RESTRICTED process only the system one.
func fallback(name string, restricted bool) []string {
	parts := strings.Split(name, "/")
	fw := slices.IndexFunc(parts, func(c string) bool { return strings.HasSuffix(c, ".framework") })
	var tail string
	var dirs []string
	if fw >= 0 {
		tail = strings.Join(parts[fw:], "/")
		dirs = []string{"/Users/Shared/Library/Frameworks", "/Library/Frameworks", "/System/Library/Frameworks"}
		if restricted {
			dirs = []string{"/System/Library/Frameworks"}
		}
	} else {
		tail = parts[len(parts)-1]
		dirs = []string{"/usr/local/lib", "/usr/lib"}
		if restricted {
			dirs = []string{"/usr/lib"}
		}
	}
	if tail == "" {
		return nil
	}
	for i, d := range dirs {
		dirs[i] = d + "/" + tail
	}
	return dirs
}

// x86Dylibs gives the x86_64 library slices of the file HOST, each with whether dyld would load it into a stub as
// far as can be told: plain x86_64 or x86_64h, built for macOS at a minos no newer than the image's OS.
func (x *libraries) x86Dylibs(host string) []x86Slice {
	data, err := os.ReadFile(host)
	if err != nil {
		return nil
	}
	var out []x86Slice
	for _, s := range codesig.Slices(data) {
		p := s.Data
		if s.CPU != codesig.CPUX8664 || len(p) < 16 || le.Uint32(p) != codesig.Magic64 || le.Uint32(p[12:]) != 6 {
			continue
		}
		ok := (s.Sub&0xFFFFFF == 3 || s.Sub&0xFFFFFF == 8) && x.osVersion != nil
		if ok {
			ok = false
			found := false
			for c, err := range codesig.LoadCommands(p, "Mach-O", 0) {
				if err != nil {
					found = false
					break
				}
				if c.Cmd == lcBuildVersion && c.Size >= 24 {
					found = found || u32(p, c.Off+8) == 1 && u32(p, c.Off+12) <= *x.osVersion
				} else if c.Cmd == lcVersionMinMacOS && c.Size >= 16 {
					found = found || u32(p, c.Off+8) <= *x.osVersion
				}
			}
			ok = found
		}
		out = append(out, x86Slice{s.Sub, p, ok})
	}
	return out
}

// unprotected says why some path dyld could try for NAME, loaded by LOADER in a process whose main executable is EXE,
// is not in protected storage, or "" if all are: every path of search, each folder and link on the way, and for
// every x86_64 library slice of each file there, that slice's non-lazy dependencies. A shared-cache install name
// ends the search.
func (x *libraries) unprotected(name, loader, exe string, rpaths []rpath, restricted bool, depth int, stack map[closureKey]bool) (string, error) {
	if _, ok := x.ids[name]; ok { // an install name of the shared cache: dyld takes the cache's image
		_, why := x.walk(name)
		return why, nil
	}
	if depth > maxDepDepth {
		return fmt.Sprintf("%s: a chain of more than %d dependencies", name, maxDepDepth), nil
	}
	var flat strings.Builder
	for _, r := range rpaths {
		flat.WriteString(r.path + "\x00" + r.owner + "\x00")
	}
	for _, op := range search(name, loader, exe, rpaths, restricted) {
		real, why := x.walk(op)
		if why != "" {
			return why, nil
		}
		if _, ok := x.ids[op]; ok {
			return "", nil
		}
		host := x.tree.Host(path.Join(x.root, strings.TrimLeft(real, "/")))
		if !isFile(host) {
			continue
		}
		for _, s := range x.x86Dylibs(host) {
			key := closureKey{exe, real, s.sub, sha256.Sum256(s.mo), flat.String(), restricted}
			if stack[key] {
				continue
			}
			if _, ok := x.closures[key]; !ok {
				stack[key] = true
				rp, err := rpathsOf(s.mo, "Mach-O")
				if err != nil {
					return "", err
				}
				own := make([]rpath, 0, len(rp)+len(rpaths))
				for _, r := range rp {
					own = append(own, rpath{r, real})
				}
				own = append(own, rpaths...)
				deps, err := dylibCommands(s.mo)
				if err != nil {
					return "", err
				}
				res := ""
				for _, d := range deps {
					if d.kind != "lazy" {
						if res, err = x.unprotected(d.name, real, exe, own, restricted, depth+1, stack); err != nil {
							return "", err
						}
						if res != "" {
							break
						}
					}
				}
				delete(stack, key)
				x.closures[key] = res
			}
			if x.closures[key] != "" {
				return x.closures[key], nil
			}
		}
	}
	return "", nil
}

// file says whether the file at PATH (a real path under ROOT) has an x86_64 slice ("x86"), else an arm64 one
// ("arm"), else "".
func (x *libraries) file(p string) string {
	if kind, ok := x.disk[p]; ok {
		return kind
	}
	kind := ""
	if host := x.tree.Host(p); isFile(host) {
		sl := codesig.FileSlices(host)
		if slices.ContainsFunc(sl, func(s codesig.HeadSlice) bool { return s.CPU == codesig.CPUX8664 }) {
			kind = "x86"
		} else if slices.ContainsFunc(sl, func(s codesig.HeadSlice) bool { return s.CPU == codesig.CPUARM64 }) {
			kind = "arm"
		}
	}
	x.disk[p] = kind
	return kind
}

func (x *libraries) underRoot(p string) string {
	if strings.HasPrefix(p, "/") {
		return path.Clean(path.Join(x.root, strings.TrimLeft(p, "/")))
	}
	return p
}

// osPath gives the path on the running system of F (a normalised path under ROOT, either spelling of it).
func (x *libraries) osPath(f string) (string, bool) {
	if x.root == "/" {
		return f, true
	}
	for _, r := range []string{x.root, x.tree.real} {
		if strings.HasPrefix(f, r+"/") {
			return f[len(r):], true
		}
	}
	return "", false
}

// candidates gives the files under ROOT dyld tries for NAME as a dependency of the main executable EXE, in order.
func (x *libraries) candidates(name, exe string, rpaths []string) []string {
	d := pyDir(exe)
	if strings.HasPrefix(name, "@executable_path/") || strings.HasPrefix(name, "@loader_path/") {
		return []string{path.Clean(d + name[strings.Index(name, "/"):])}
	}
	if strings.HasPrefix(name, "@rpath/") {
		var out []string
		for _, rp := range rpaths {
			var base string
			switch {
			case strings.HasPrefix(rp, "@executable_path") || strings.HasPrefix(rp, "@loader_path"):
				base = d + rp[strings.Index(rp, "_path")+5:]
			case strings.HasPrefix(rp, "/"):
				base = x.underRoot(rp)
			default:
				continue
			}
			out = append(out, path.Clean(base+"/"+name[7:]))
		}
		return out
	}
	if strings.HasPrefix(name, "/") {
		return []string{x.underRoot(name)}
	}
	return nil
}

// resolve says how NAME loads: from the cache ("cache", its OS path), from a file with a loadable x86_64 slice
// ("disk"), as a guest image ("guest"), or not at all ("").
func (x *libraries) resolve(name, exe string, rpaths []string) (where, file string) {
	for _, f := range x.candidates(name, exe, rpaths) {
		if op, ok := x.osPath(f); ok {
			if _, ok := x.ids[op]; ok {
				return "cache", op
			}
		}
		kind := x.file(f)
		if kind == "x86" && slices.ContainsFunc(x.x86Dylibs(x.tree.Host(f)), func(s x86Slice) bool { return s.okay }) {
			return "disk", f
		}
		if kind == "arm" {
			return "guest", f
		}
	}
	return "", ""
}

// coreFoundation reports whether loading the cache images NAMES brings in CoreFoundation (their non-lazy
// dependencies, transitively).
func (x *libraries) coreFoundation(names []string) (bool, error) {
	seen := map[string]bool{}
	var todo []string
	for _, n := range names {
		if _, ok := x.ids[n]; ok {
			todo = append(todo, n)
		}
	}
	for len(todo) > 0 {
		n := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		p, ok := x.ids[n]
		if !ok {
			p = n
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		im, err := x.cache.Image(p)
		if err != nil {
			return false, err
		}
		if im == nil {
			continue
		}
		for _, d := range im.Deps {
			if _, ok := x.ids[d.Name]; ok && d.Kind != "lazy" {
				todo = append(todo, d.Name)
			}
		}
	}
	return seen[cfPath], nil
}

type skip struct{ name, why string }

// cxxOrdinals gives the library ordinals the program imports a C++ (__Z) name from (src/macho.c dep_cxx); none if
// its imports cannot be read.
func cxxOrdinals(p string, mo []byte) map[int]bool {
	out := map[int]bool{}
	im, err := codesig.NewImage(func(o, n uint64) []byte { return sub(mo, o, o+n) }, 0, p, nil)
	if err != nil {
		return out
	}
	imports, err := im.Imports()
	if err != nil {
		return out
	}
	for _, i := range imports {
		if i.Ordinal > 0 && strings.HasPrefix(i.Name, "__Z") {
			out[i.Ordinal] = true
		}
	}
	return out
}

// nativeDeps gives the program's dependencies the stub links, in the program's load-command order (weak stays weak;
// re-export and upward are plain loads), and the ones it does not, each with why: libraries the stub links itself,
// lazy loads, libraries that load as guest images or are missing, a file with an arm64 slice the program imports
// C++ names from, and a file outside protected storage.
func nativeDeps(src string, mo []byte, hardened bool, x *libraries, stubDeps map[string]bool) (links []dylib, skipped []skip, err error) {
	exe := x.tree.Resolve(src)
	rpaths, err := rpathsOf(mo, "Mach-O")
	if err != nil {
		return nil, nil, err
	}
	deps, err := dylibCommands(mo)
	if err != nil {
		return nil, nil, err
	}
	cxx := cxxOrdinals(src, mo)
	for k, d := range deps {
		if stubDeps[d.name] {
			continue
		}
		if d.kind == "lazy" {
			skipped = append(skipped, skip{d.name, "lazy"})
			continue
		}
		where, f := x.resolve(d.name, exe, rpaths)
		if where == "" {
			skipped = append(skipped, skip{d.name, "not found"})
			continue
		}
		if where == "guest" {
			skipped = append(skipped, skip{d.name, "guest image"})
			continue
		}
		if where == "disk" && cxx[k+1] && x.file(f) == "x86" {
			data, err := os.ReadFile(x.tree.Host(f))
			if err != nil {
				return nil, nil, err
			}
			if codesig.HasCPU(data, codesig.CPUARM64) && d.name != libCXX {
				skipped = append(skipped, skip{d.name, "C++ interface with an arm64 slice (guest_cxx_library)"})
				continue
			}
		}
		why := exe + " (not under the root)"
		if eo, ok := x.osPath(exe); ok {
			rp := make([]rpath, len(rpaths))
			for i, r := range rpaths {
				rp[i] = rpath{r, eo}
			}
			if why, err = x.unprotected(d.name, eo, eo, rp, hardened, 0, map[closureKey]bool{}); err != nil {
				return nil, nil, err
			}
		}
		if why != "" {
			skipped = append(skipped, skip{d.name, fmt.Sprintf("outside protected storage (%s): hao loads it after library validation", why)})
			continue
		}
		kind := "load"
		if d.kind == "weak" {
			kind = "weak"
		}
		links = append(links, dylib{kind, d.name, d.current, d.compat})
	}
	return links, skipped, nil
}
