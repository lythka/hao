package write

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const manifestName = "manifest.json"

// Manifest is HAO/manifest.json: every file with its sha256, size and mode, and every link with its target. hao install
// on the MacBook Pro checks the drive against it before it erases anything.
type Manifest struct {
	Bytes   int64             `json:"bytes"` // what checking it reads: each hard-linked file once
	Files   map[string]File   `json:"files"`
	Format  int               `json:"format"`
	Links   map[string]string `json:"links"`
	Release *string           `json:"release_sha256"`
}

// File is one file of a Manifest.
type File struct {
	Mode   string `json:"mode"` // "0644"
	SHA256 string `json:"sha256"`
	Size   *int64 `json:"size"`
}

// Problem is one difference between a drive and its manifest, in stick.py's words.
type Problem struct{ Path, What string }

func (p Problem) String() string { return p.Path + ": " + p.What }

// skippedTop is what the manifest leaves out at the top of HAO: what macOS, the user and hao install add.
func skippedTop(name string) bool {
	switch name {
	case manifestName, "reports", "logs", ".fseventsd", ".Spotlight-V100", ".Trashes", ".TemporaryItems", ".DS_Store",
		".DocumentRevisions-V100", volumeIcon, buildDir:
		return true
	}
	return strings.HasPrefix(name, "hao-install-")
}

// systemName leaves out macOS's own folders at the top of a volume, which this user may not read.
func systemName(name string, _ fs.FileInfo) bool {
	switch name {
	case ".fseventsd", ".Spotlight-V100", ".Trashes", ".TemporaryItems", ".DocumentRevisions-V100":
		return true
	}
	return false
}

// covered is everything on HAO the manifest covers. Below the top only the Finder's .DS_Store is left out, and only a real one.
func covered(ctx context.Context, root *os.Root) ([]entry, error) {
	all, err := list(ctx, root, ".", func(name string, info fs.FileInfo) bool {
		return !strings.Contains(name, "/") && skippedTop(name) || path.Base(name) == ".DS_Store" && finderFile(root, name, info)
	})
	return slices.DeleteFunc(all, func(e entry) bool { return e.info.IsDir() }), err
}

func finderFile(root *os.Root, name string, info fs.FileInfo) bool {
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	f, err := plain(root, name)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 8)
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == "\x00\x00\x00\x01Bud1"
}

// linkProblem says when a link on HAO leads into what the manifest leaves out.
func linkProblem(name, target string) string {
	if path.IsAbs(target) {
		return ""
	}
	inside := path.Join(path.Dir(name), target)
	first, _, _ := strings.Cut(inside, "/")
	if inside != "." && !strings.HasPrefix(inside, "..") && skippedTop(first) {
		return fmt.Sprintf("%s links into %s, which the manifest does not cover", name, first)
	}
	return ""
}

// uniqueBytes is what reading ENTRIES reads: each hard-linked file once.
func uniqueBytes(entries []entry) int64 {
	seen := map[uint64]bool{}
	var n int64
	for _, e := range entries {
		if e.info.Mode().IsRegular() && !seen[node(e.info)] {
			seen[node(e.info)] = true
			n += e.info.Size()
		}
	}
	return n
}

// Verify is work.StepVerify: every file on the drive is read once and compared with what was written, the rows made on
// the drive with their sha256, and only then HAO gets its manifest. Without it hao install refuses the drive.
func (d *Drive) Verify(ctx context.Context, rep *work.Report) error {
	return d.stop(ctx, "the USB drive could not be read back", d.verify(ctx, rep))
}

func (d *Drive) verify(ctx context.Context, rep *work.Report) error {
	if err := d.Check(ctx); err != nil {
		return err
	}
	v := d.kit()
	entries, err := covered(ctx, v.root)
	if err != nil {
		return err
	}
	total := uniqueBytes(entries)
	for _, f := range d.vols[:2] {
		for name := range f.byName {
			info, err := f.root.Lstat(name)
			if err != nil {
				return damaged([]Problem{{f.name + "/" + name, "missing"}})
			}
			total += info.Size()
		}
	}
	rep.Phase("reading back", total)
	var bad []Problem
	files := 0
	for _, f := range d.vols[:2] {
		for _, name := range slices.Sorted(maps.Keys(f.byName)) {
			rep.Item(path.Base(name))
			got, err := hashOf(ctx, rep, f.root, name)
			if err != nil {
				return err
			}
			if got != f.byName[name] {
				bad = append(bad, Problem{f.name + "/" + name, "different content (sha256)"})
			}
			files++
		}
	}
	m, sums, more, err := d.readKit(ctx, rep, entries)
	if err != nil {
		return err
	}
	bad = append(bad, more...)
	for _, r := range d.rows {
		for _, at := range r.places {
			got, err := contentSHA256(ctx, v.root, at, r.row.Without, func(name string) (string, error) {
				info, err := v.root.Lstat(name)
				if err != nil {
					return "", err
				}
				if s := sums[node(info)]; s != "" {
					return s, nil
				}
				return "", fmt.Errorf("%s was not read", name)
			})
			if err != nil {
				return err
			}
			if got != r.row.SHA256 {
				bad = append(bad, Problem{at, fmt.Sprintf("sha256 %s, not %s of the row %s", got, r.row.SHA256, r.row.Name)})
			}
		}
	}
	if len(bad) > 0 {
		for _, p := range bad[:min(len(bad), 50)] {
			rep.Log(work.Error, p.String())
		}
		return damaged(bad)
	}
	if err := d.Check(ctx); err != nil {
		return err
	}
	b, err := pyJSON(m)
	if err != nil {
		return err
	}
	if err := v.writeNew(ctx, manifestName, b); err != nil {
		return err
	}
	rep.Note(fmt.Sprintf("%d files, each read back", files+len(m.Files)))
	return nil
}

// readKit reads every file of HAO and returns its manifest, the sha256 by file number, and what is not as it was written.
func (d *Drive) readKit(ctx context.Context, rep *work.Report, entries []entry) (*Manifest, map[uint64]string, []Problem, error) {
	v := d.kit()
	m := &Manifest{Format: 1, Files: map[string]File{}, Links: map[string]string{}, Bytes: uniqueBytes(entries)}
	sums := map[uint64]string{}
	var bad []Problem
	for _, e := range entries {
		if !utf8.ValidString(e.name) || !utf8.ValidString(e.link) {
			bad = append(bad, Problem{e.name, "a name that is not text"})
			continue
		}
		if e.isLink() {
			if why := linkProblem(e.name, e.link); why != "" {
				bad = append(bad, Problem{e.name, why})
			}
			m.Links[e.name] = e.link
			continue
		}
		if !e.info.Mode().IsRegular() {
			bad = append(bad, Problem{e.name, "neither a file nor a link"})
			continue
		}
		n := node(e.info)
		if sums[n] == "" {
			rep.Item(e.name)
			var err error
			if sums[n], err = hashOf(ctx, rep, v.root, e.name); err != nil {
				return nil, nil, nil, err
			}
		}
		size := e.info.Size()
		m.Files[e.name] = File{Mode: perm(e.info), SHA256: sums[n], Size: &size}
		switch want, known := v.byNode[n]; {
		case known && want != sums[n]:
			bad = append(bad, Problem{e.name, "different content (sha256)"})
		case !known && d.owned(e.name):
			bad = append(bad, Problem{e.name, "a file hao did not write"})
		}
	}
	for _, name := range v.paths { // asked by the name it was written with: the volume may store it in another form
		if _, err := v.root.Lstat(name); err != nil {
			bad = append(bad, Problem{name, "missing"})
		}
	}
	if f, ok := m.Files["release.json"]; ok {
		m.Release = &f.SHA256
	}
	return m, sums, bad, nil
}

// owned reports a file in a folder that holds only what hao wrote, and not in a row made on the drive, which its own
// sha256 covers.
func (d *Drive) owned(name string) bool {
	for _, r := range d.rows {
		for _, at := range r.places {
			if strings.HasPrefix(name, at+"/") {
				return false
			}
		}
	}
	first, _, in := strings.Cut(name, "/")
	return in && slices.Contains(d.ours, first)
}

func damaged(bad []Problem) error {
	what := fmt.Sprintf("%d files are not as they were written, the first %s", len(bad), bad[0])
	if len(bad) == 1 {
		what = bad[0].String()
	}
	return &work.Stop{What: "the USB drive did not keep what was written to it", Why: what, Left: left,
		Do: []string{"Make the installer again. The downloads are kept.", "If it happens again, use another USB drive."}, Err: errors.New(what)}
}

// writeNew puts DATA at NAME at once: a new file beside it, on the drive, then renamed over it. It follows no link.
func (v *volume) writeNew(ctx context.Context, name string, data []byte) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	part := name + ".part"
	if err := v.root.Remove(part); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := v.root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, bytes.NewReader(data))
	if err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close()); err == nil {
		err = v.root.Rename(part, name)
	}
	if err != nil {
		return errors.Join(err, v.root.Remove(part))
	}
	top, err := v.root.Open(".")
	if err != nil {
		return err
	}
	defer top.Close()
	return top.Sync()
}

// CheckManifest is what on HAO, mounted at TOP, differs from its manifest; nothing when the drive is as it was written.
// Every listed file is read, and a file or link that is not listed is a problem too. REP counts the bytes.
func CheckManifest(ctx context.Context, rep *work.Report, top string) ([]Problem, error) {
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	m, err := readManifest(root)
	if err != nil {
		return []Problem{{manifestName, err.Error()}}, nil
	}
	entries, err := covered(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("the drive could not be read completely: %w", err)
	}
	rep.Phase("checking", uniqueBytes(entries))
	var bad []Problem
	found, sums := map[string]bool{}, map[uint64]string{}
	for _, e := range entries {
		found[e.name] = true
		add := func(what string) { bad = append(bad, Problem{e.name, what}) }
		if e.isLink() {
			if want, ok := m.Links[e.name]; !ok {
				add("a link that is not in the manifest")
			} else if want != e.link {
				add("the link points elsewhere")
			} else if why := linkProblem(e.name, e.link); why != "" {
				add(why)
			}
			continue
		}
		want, ok := m.Files[e.name]
		switch {
		case !e.info.Mode().IsRegular():
			add("neither a file nor a link")
		case !ok:
			add("a file that is not in the manifest")
		case e.info.Size() != *want.Size:
			add("a different size")
		case perm(e.info) != want.Mode:
			add("a different mode")
		default:
			n := node(e.info)
			if sums[n] == "" {
				rep.Item(e.name)
				if sums[n], err = hashOf(ctx, rep, root, e.name); err != nil {
					return bad, fmt.Errorf("the drive could not be read completely: %w", err)
				}
			}
			if sums[n] != want.SHA256 {
				add("different content (sha256)")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Files)) {
		if !found[name] {
			bad = append(bad, Problem{name, "missing"})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Links)) {
		if !found[name] {
			bad = append(bad, Problem{name, "missing"})
		}
	}
	return bad, nil
}

func readManifest(root *os.Root) (*Manifest, error) {
	f, err := plain(root, manifestName)
	if err != nil {
		return nil, fmt.Errorf("missing or unreadable (%w)", err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("missing or unreadable (%w)", err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("not a format-1 manifest (%w)", err)
	}
	ok := m.Format == 1 && m.Files != nil && m.Links != nil
	for _, f := range m.Files {
		ok = ok && len(f.SHA256) == 64 && f.Size != nil && f.Mode != ""
	}
	if !ok {
		return nil, errors.New("not a format-1 manifest")
	}
	return &m, nil
}

// pyJSON is Python's json.dumps(V, indent=1, sort_keys=True) and a line end, byte for byte, so it does not matter which
// of the two wrote a drive. A struct's fields are in the order of their names.
func pyJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, r := range b.String() {
		switch {
		case r < 0x7f:
			out.WriteByte(byte(r))
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.Bytes(), nil
}
