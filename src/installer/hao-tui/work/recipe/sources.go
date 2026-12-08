package recipe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// What can become of a declared path other than its file.
type (
	// unresolved: its source was not found. Reported with the reason, never guessed.
	unresolved struct{ msg string }
	// deferred: it can only be made on the target, after what AFTER names.
	deferred struct {
		msg   string
		after []any
	}
	// skipped: every writer of it is an edit for other targets.
	skipped struct{ msg string }
)

func (e *unresolved) Error() string { return e.msg }
func (e *deferred) Error() string   { return e.msg }
func (e *skipped) Error() string    { return e.msg }

func unresolvedf(format string, a ...any) error { return &unresolved{fmt.Sprintf(format, a...)} }

// osText is a file error as Python's OSError prints it, which is what a report's reason holds for one.
func osText(err error) string {
	var pe *fs.PathError
	var no syscall.Errno
	if errors.As(err, &pe) && errors.As(pe.Err, &no) {
		text := no.Error()
		return fmt.Sprintf("[Errno %d] %s: '%s'", int(no), strings.ToUpper(text[:1])+text[1:], pe.Path)
	}
	return err.Error()
}

// Rows is where the input rows are, as the engine reads them.
type Rows interface {
	// Path is where ROW's file or folder is; false when the row is not there. An error stops the run: a row that is there
	// and is not what its sha256 says is never used and never passed over.
	Path(row string) (string, bool, error)
	Without(row string) []string // the paths ROW's sha256 leaves out: made later, so they may be absent
	Names() []string             // every row
}

// sources is where base files and input rows come from.
type sources struct {
	rows        Rows
	oclpPayload string                              // OCLP hardware artifact's payload folder
	oclpMap     [][3]string                         // destination, operation, path in the payload
	system      string                              // Golden Gate's own system root
	tahoe       []string                            // donor payload roots, each rooted at /
	builds      func(recipe string) (string, error) // a recipe's make.sh output folder; "" when it has none
	baseRoot    string                              // the volume the overlay goes onto (a Recovery's BaseSystem): read only

	tars     map[string]*tarFile
	names    map[string]map[string]*member
	archives map[string]map[string]*member
}

func (s *sources) close() {
	for _, t := range s.tars {
		t.Close()
	}
	s.tars, s.names, s.archives = nil, nil, nil
}

func (s *sources) row(row string) (string, error) {
	if s.rows == nil {
		return "", nil
	}
	p, ok, err := s.rows.Path(row)
	if err != nil || !ok {
		return "", err
	}
	return p, nil
}

// newSources reads what the rows say about OCLP's payload and the Tahoe donors.
func newSources(rows Rows, system, baseRoot string, builds func(string) (string, error)) (*sources, error) {
	s := &sources{rows: rows, system: system, baseRoot: baseRoot, builds: builds}
	art, err := s.row("oclp_hardware")
	if err != nil {
		return nil, err
	}
	if art != "" {
		s.oclpPayload = filepath.Join(art, "payload")
		if file := filepath.Join(art, "install-map.json"); isFile(file) {
			m, err := readObject(file)
			if err != nil {
				return nil, err
			}
			for _, e := range list(get(m, "entries")) {
				s.oclpMap = append(s.oclpMap, [3]string{strings.TrimLeft(str(get(e, "destination")), "/"), str(get(e, "operation")),
					str(get(e, "support_package_relative_path"))})
			}
		}
	}
	names := slices.Clone(rows.Names())
	slices.Sort(names)
	for _, row := range names { // only the donor rows are read
		if !strings.HasPrefix(row, "tahoe_") || !strings.HasSuffix(row, "_donors") {
			continue
		}
		p, err := s.row(row)
		if err != nil {
			return nil, err
		}
		if p == "" || !isDir(filepath.Join(p, "payload")) {
			continue
		}
		roots, err := os.ReadDir(filepath.Join(p, "payload"))
		if err != nil {
			return nil, err
		}
		for _, r := range roots {
			if isDir(filepath.Join(p, "payload", r.Name())) {
				s.tahoe = append(s.tahoe, filepath.Join(p, "payload", r.Name()))
			}
		}
	}
	return s, nil
}

// plainFile reports a file that is not a link.
func plainFile(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

// moved is the bytes of REL on the volume the overlay is installed onto (an origin "moved_from").
func (s *sources) moved(rel string) ([]byte, error) {
	if s.baseRoot == "" {
		return nil, unresolvedf("no --base-root for a file moved from %s", rel)
	}
	if p := filepath.Join(s.baseRoot, rel); plainFile(p) {
		return os.ReadFile(p)
	}
	return nil, unresolvedf("%s is not in %s", rel, s.baseRoot)
}

// base is the bytes of PATH in the layer KIND, before any recipe.
func (s *sources) base(rel, kind string) ([]byte, error) {
	if s.baseRoot != "" { // a Recovery overlay: an edited file's bytes are the BaseSystem's own
		if p := filepath.Join(s.baseRoot, rel); plainFile(p) {
			return os.ReadFile(p)
		}
		return nil, unresolvedf("%s is not in %s", rel, s.baseRoot)
	}
	switch kind {
	case "oclp":
		if strings.HasPrefix(rel, "EFI/") {
			return nil, &deferred{msg: "the EFI partition is built on the target (OpenCore config from build-efi)"}
		}
		hit := ""
		for _, e := range s.oclpMap {
			if rel == e[0] || strings.HasPrefix(rel, strings.TrimRight(e[0], "/")+"/") {
				hit = filepath.Join(s.oclpPayload, e[2])
				if rel != e[0] {
					below, _ := filepath.Rel(e[0], rel)
					hit = filepath.Join(hit, below)
				}
			}
		}
		if hit != "" && isFile(hit) {
			return os.ReadFile(hit)
		}
		return nil, unresolvedf("OCLP payload has no file for %s", rel)
	case "apple":
		if s.system == "" {
			return nil, unresolvedf("no --system root for Golden Gate files")
		}
		if p := filepath.Join(s.system, rel); isFile(p) {
			return os.ReadFile(p)
		}
		return nil, unresolvedf("%s is not in the Golden Gate system at %s", rel, s.system)
	case "tahoe":
		for _, root := range s.tahoe {
			if p := filepath.Join(root, rel); isFile(p) {
				return os.ReadFile(p)
			}
		}
		return nil, unresolvedf("no Tahoe donor payload has %s", rel)
	}
	return nil, unresolvedf("base kind %s", kind)
}

// tar is the open tar ARCHIVE with its entries by name, read once (a harvest tar holds thousands).
func (s *sources) tar(archive string) (*tarFile, map[string]*member, error) {
	if t, ok := s.tars[archive]; ok {
		return t, s.names[archive], nil
	}
	t, err := openTar(archive, false)
	if err != nil {
		return nil, nil, err
	}
	if s.tars == nil {
		s.tars, s.names = map[string]*tarFile{}, map[string]map[string]*member{}
	}
	s.tars[archive], s.names[archive] = t, t.byName()
	return t, s.names[archive], nil
}

// rowFile is the bytes a whole-file origin installs: SOURCE inside the row when declared (a tar's member as
// "ARCHIVE!MEMBER"), the row itself when it is a file, else PATH inside it.
func (s *sources) rowFile(row, rel, source string) ([]byte, error) {
	src, err := s.row(row)
	if err != nil {
		return nil, err
	}
	if src == "" {
		return nil, unresolvedf("row %s is not resolved", row)
	}
	if source != "" {
		archive, member, _ := strings.Cut(source, "!")
		if member != "" {
			why := "'" + member + "'"
			t, names, err := s.tar(filepath.Join(src, archive))
			if err == nil {
				var data []byte
				if m := names[member]; m != nil {
					if data, err = t.content(m); err == nil && data != nil {
						return data, nil
					}
				}
			}
			if err != nil {
				why = osText(err)
			}
			return nil, unresolvedf("row %s: no %s in %s (%s)", row, member, archive, why)
		}
		if p := filepath.Join(src, source); isFile(p) {
			return os.ReadFile(p)
		}
		return nil, unresolvedf("row %s has no %s", row, source)
	}
	if isFile(src) {
		return os.ReadFile(src)
	}
	for _, cand := range []string{filepath.Join(src, rel), filepath.Join(src, "root", rel), filepath.Join(src, "payload", rel), filepath.Join(src, "replace", rel)} {
		if isFile(cand) {
			return os.ReadFile(cand)
		}
	}
	return nil, unresolvedf("row %s (a folder) has no %s; declare \"source\" for it", row, rel)
}

func memberMeta(m *member) map[string]any {
	return map[string]any{"mode": fmt.Sprintf("%04o", m.mode&0o7777), "owner": fmt.Sprintf("%d:%d", m.uid, m.gid), "mtime": m.mtime}
}

// memberAttrs is how `tar -xp --numeric-owner` installs the tar member SOURCE ("ARCHIVE!MEMBER") of ROW (its mode, numeric
// owner and time), and every folder that tar holds, above the member or not. Nothing for what is not a tar member.
func (s *sources) memberAttrs(row, source string) (map[string]any, map[string]map[string]any, error) {
	archive, name, _ := strings.Cut(source, "!")
	src, err := s.row(row)
	if err != nil || name == "" || src == "" {
		return nil, nil, err
	}
	_, names, err := s.tar(filepath.Join(src, archive))
	if err != nil {
		return nil, nil, nil // as the Python: a tar that cannot be read gives no attributes
	}
	m := names[name]
	if m == nil {
		return nil, nil, nil
	}
	dirs := map[string]map[string]any{}
	for n, d := range names {
		if n = strings.TrimRight(n, "/"); d.typ == '5' && n != "" && n != "." {
			dirs[n] = memberMeta(d)
		}
	}
	return memberMeta(m), dirs, nil
}

// pyPath is str(pathlib.Path(a, b)): joined, without "." parts, doubled or trailing slashes; ".." stays.
func pyPath(parts ...string) string {
	joined := ""
	for _, p := range parts {
		if strings.HasPrefix(p, "/") {
			joined = p
		} else if joined == "" || strings.HasSuffix(joined, "/") {
			joined += p
		} else {
			joined += "/" + p
		}
	}
	var out []string
	for _, c := range strings.Split(joined, "/") {
		if c != "" && c != "." {
			out = append(out, c)
		}
	}
	text := strings.Join(out, "/")
	if strings.HasPrefix(joined, "/") {
		return "/" + text
	}
	if text == "" {
		return "."
	}
	return text
}

// below lists everything under ROOT (links not followed) as paths from it.
func below(root string) (files, links []string, any bool, err error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, false, err
	}
	err = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == real {
			return nil
		}
		any = true
		rel, _ := filepath.Rel(real, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			links = append(links, rel)
		case d.Type().IsRegular():
			files = append(files, rel)
		}
		return nil
	})
	return files, links, any, err
}

// treeRoot is the folder of ROW a tree comes from: never the whole row, but the folder named by SOURCE, by its install path
// or by its own name. "" for a tree the row's sha256 leaves out and that is not there yet: the overlay installs it empty.
func (s *sources) treeRoot(row, rel, source string) (string, error) {
	src, err := s.row(row)
	if err != nil {
		return "", err
	}
	if src == "" || !isDir(src) {
		return "", unresolvedf("row %s is not a folder", row)
	}
	names := []string{rel, "root/" + rel, path.Base(rel)}
	if source != "" {
		names = []string{source}
	}
	for _, name := range names {
		cand := filepath.Join(src, name)
		if !isDir(cand) {
			continue
		}
		if entries, err := os.ReadDir(cand); err != nil {
			return "", err
		} else if len(entries) > 0 {
			return cand, nil
		}
	}
	// made later on the user's Mac (hao_runtime's AOT caches after the first boot): a row made on this Mac has none yet
	for _, n := range names[:min(2, len(names))] {
		for _, w := range s.rows.Without(row) {
			if w = strings.TrimRight(w, "/"); n == w || strings.HasPrefix(n, w+"/") {
				return "", nil
			}
		}
	}
	return "", unresolvedf("row %s has no folder for %s", row, rel)
}

// rowTree is every file (no link) of a row's folder, under the install path REL.
func (s *sources) rowTree(row, rel, source string) (map[string][]byte, error) {
	cand, err := s.treeRoot(row, rel, source)
	out := map[string][]byte{}
	if err != nil || cand == "" {
		return out, err
	}
	files, _, _, err := below(cand)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if out[pyPath(rel, f)], err = os.ReadFile(filepath.Join(cand, f)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rowTreeLinks are the symbolic links in the tree rowTree reads (a framework's Versions/Current), as the overlay installs
// them.
func (s *sources) rowTreeLinks(row, rel, source string) (map[string]map[string]any, error) {
	cand, err := s.treeRoot(row, rel, source)
	out := map[string]map[string]any{}
	if err != nil || cand == "" {
		return out, err
	}
	_, links, _, err := below(cand)
	if err != nil {
		return nil, err
	}
	for _, f := range links {
		target, err := os.Readlink(filepath.Join(cand, f))
		if err != nil {
			return nil, err
		}
		out[pyPath(rel, f)] = map[string]any{"target": target, "mode": "0755", "owner": "root:wheel"}
	}
	return out, nil
}

// archive is the entries of ARCHIVE in ROW (ARCHIVE empty: the row file itself), read once.
func (s *sources) archive(row, archive string) (map[string]*member, error) {
	src, err := s.row(row)
	if err != nil {
		return nil, err
	}
	if src == "" {
		return nil, unresolvedf("row %s is not resolved", row)
	}
	file := src
	if archive != "" {
		file = filepath.Join(src, archive)
	}
	if m, ok := s.archives[file]; ok {
		return m, nil
	}
	m, err := archiveMembers(file)
	if err != nil {
		what := archive
		if what == "" {
			what = "the row"
		}
		return nil, unresolvedf("row %s: %s is not a readable archive (%s)", row, what, osText(err))
	}
	if s.archives == nil {
		s.archives = map[string]map[string]*member{}
	}
	s.archives[file] = m
	return m, nil
}

// made is the files of one declaration with what each is installed with.
type made struct {
	files map[string][]byte
	meta  map[string]map[string]any // each file's attributes
	dirs  map[string]map[string]any
	links map[string]map[string]any
}

func octal(v any) (int64, error) {
	s, ok := v.(string)
	if v == nil {
		s, ok = "0", true
	}
	if !ok {
		return 0, fmt.Errorf("mode_clear %s is not an octal number", pyRepr(v))
	}
	return strconv.ParseInt(s, 8, 64)
}

// buildTree is BUILD in RECIPE's make.sh output (origin "build"): the file, or every file under it, each with the staged
// file's mode (not its time: make.sh runs once for a build). INSTALL gives "owner", "flags" and "mode_clear". A link is
// refused.
func (s *sources) buildTree(recipe, build, rel string, install any) (*made, error) {
	folder := ""
	if s.builds != nil {
		var err error
		if folder, err = s.builds(recipe); err != nil {
			return nil, err
		}
	}
	if folder == "" {
		return nil, unresolvedf("%s: no make.sh output to read %s from", recipe, build)
	}
	cand := filepath.Join(folder, build)
	st, err := os.Lstat(cand)
	if err != nil || st.Mode()&fs.ModeSymlink != 0 {
		return nil, unresolvedf("%s: its make.sh output has no %s", recipe, build)
	}
	type found struct{ dest, file string }
	var all []found
	if st.Mode().IsRegular() {
		all = []found{{rel, cand}}
	} else {
		err := filepath.WalkDir(cand, func(p string, d fs.DirEntry, err error) error {
			if err != nil || p == cand {
				return err
			}
			if st, err := os.Stat(p); err == nil && st.IsDir() { // a folder, or a link to one: passed over
				return nil
			}
			below, _ := filepath.Rel(cand, p)
			all = append(all, found{pyPath(rel, below), p})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	clear, err := octal(get(install, "mode_clear"))
	if err != nil {
		return nil, err
	}
	owner := "root:wheel"
	if o, ok := get(install, "owner").(string); ok {
		owner = o
	}
	out := &made{files: map[string][]byte{}, meta: map[string]map[string]any{}, dirs: map[string]map[string]any{}, links: map[string]map[string]any{}}
	for _, f := range all {
		if !plainFile(f.file) {
			in, _ := filepath.Rel(folder, f.file)
			return nil, unresolvedf("%s: %s in its make.sh output is not a file", recipe, in)
		}
		st, err := os.Stat(f.file)
		if err != nil {
			return nil, err
		}
		if out.files[f.dest], err = os.ReadFile(f.file); err != nil {
			return nil, err
		}
		out.meta[f.dest] = map[string]any{"mode": fmt.Sprintf("%04o", int64(modeBits(st.Mode()))&^clear), "owner": owner,
			"flags": append([]any{}, list(get(install, "flags"))...)}
	}
	return out, nil
}

// modeBits are the permission bits of M with the set-id and sticky bits, as st_mode & 0o7777.
func modeBits(m fs.FileMode) uint32 {
	bits := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// archiveTree is what `tar -xp --numeric-owner` (a tar) or `ditto -x` (a ditto cpio) unpacks of SOURCE ("ARCHIVE!MEMBER":
// every member at or under MEMBER) at REL, each with its member's mode, numeric owner, time, flags and extended attributes.
// EXCLUDE: paths under REL left out with everything below them. INSTALL is what a script changed after unpacking: "owner"
// (every entry), "flags" (added to every file and folder; a link keeps its own), "mode_clear" and "drop_xattrs".
func (s *sources) archiveTree(row, rel, source string, install, exclude any) (*made, error) {
	archive, top, _ := strings.Cut(source, "!")
	top = strings.Trim(top, "/")
	members, err := s.archive(row, archive)
	if err != nil {
		return nil, err
	}
	if _, ok := members[top]; top != "" && !ok {
		any := false
		for n := range members {
			any = any || strings.HasPrefix(n, top+"/")
		}
		if !any {
			what := archive
			if what == "" {
				what = "the archive"
			}
			return nil, unresolvedf("row %s: %s has nothing at %s", row, what, top)
		}
	}
	clear, err := octal(get(install, "mode_clear"))
	if err != nil {
		return nil, err
	}
	drop := strs(get(install, "drop_xattrs"))
	out := &made{files: map[string][]byte{}, meta: map[string]map[string]any{}, dirs: map[string]map[string]any{}, links: map[string]map[string]any{}}
	for name, m := range members {
		if top != "" && name != top && !strings.HasPrefix(name, top+"/") {
			continue
		}
		below := name
		if top != "" {
			below = strings.TrimLeft(name[len(top):], "/")
		}
		if slices.ContainsFunc(strs(exclude), func(x string) bool { return below == x || strings.HasPrefix(below, strings.TrimRight(x, "/")+"/") }) {
			continue
		}
		dest := rel
		if below != "" {
			dest = pyPath(rel, below)
		}
		owner := fmt.Sprintf("%d:%d", m.uid, m.gid)
		if truthy(get(install, "owner")) {
			owner = str(get(install, "owner"))
		}
		attrs := map[string]any{"mode": fmt.Sprintf("%04o", m.mode&^clear), "owner": owner, "mtime": m.mtime}
		flags := slices.Clone(m.flags)
		if m.kind != 'l' {
			flags = append(flags, strs(get(install, "flags"))...)
		}
		slices.Sort(flags)
		flags = slices.Compact(flags)
		xattrs := map[string]any{}
		for k, v := range m.xattrs {
			if !slices.Contains(drop, k) {
				xattrs[k] = hex.EncodeToString(v)
			}
		}
		if len(flags) > 0 {
			attrs["flags"] = flags
		}
		if len(xattrs) > 0 {
			attrs["xattrs"] = xattrs
		}
		switch m.kind {
		case 'd':
			attrs["set"] = true
			out.dirs[dest] = attrs
		case 'l':
			attrs["target"] = m.link
			out.links[dest] = attrs
		default:
			data, err := m.read()
			if err != nil {
				return nil, err
			}
			attrs["flags"] = append([]string{}, flags...)
			out.files[dest], out.meta[dest] = data, attrs
		}
	}
	return out, nil
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
