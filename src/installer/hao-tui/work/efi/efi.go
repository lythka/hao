// Package efi makes a target's base EFI tree, the OpenCore startup files of an image or an installer drive, from the
// record a release carries and the pinned archives: OpenCore Legacy Patcher's source, the OpenCore release and, for the
// generic target, the VirtualSMC release and HfsPlus.efi.
//
// OpenCore Legacy Patcher's own builder decides what a model's tree holds. It runs once, when the release is cut
// (pipeline/efi-record make), and the record says the result: every folder and file with its mode and sha256, each file
// by the archive member that has its bytes, and the few files the builder wrote itself (config.plist, the USB maps) as
// content. Here files are copied and checked; nothing is decided, and no Python runs. A model the record does not have
// is refused.
package efi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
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
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// Row is the input row that is the record, and the archives' names in it.
const (
	Row         = "efi_record"
	OCLPSource  = "oclp_source"          // OpenCore Legacy Patcher's source archive (row oclp_source)
	OpenCore    = "opencore"             // the OpenCore release (row opencore_release)
	VirtualSMC  = "virtualsmc_release"   // the VirtualSMC release (row virtualsmc_release)
	HFSPlus     = "ocbinarydata_hfsplus" // HfsPlus.efi (row ocbinarydata_hfsplus)
	BaseOCLP    = "oclp"
	BaseTested  = "qemu_reference"
	maxRecord   = 256 << 20 // a record of every model is about 7 MB
	maxTree     = 1 << 30   // a tree is about 35 MB
	what        = "the OpenCore files could not be made"
	nothingMade = "nothing was made"
)

// Archive is a pinned file the record names files in.
type Archive struct {
	Path string
	Pin  apple27.Pin
}

// Config is what the tree is made from.
type Config struct {
	Record    string             // the release's record (input row efi_record), a local file
	RecordPin apple27.Pin        // what it must be
	Base      string             // the target's "efi_build" base: BaseOCLP (also for a target that names none) or BaseTested
	Name      string             // BaseOCLP: the target's model, as "MacBookPro9,2"; BaseTested: the target's name, as "generic"
	Settings  map[string]any     // the target's "efi_build" settings as encoding/json reads them; none for BaseTested
	Archives  map[string]Archive // the archives by their names in the record; only those the tree needs are read
	Work      string             // a folder of this user's on the volume of Out; the tree's size is used there until it is checked
	Out       string             // the tree to make: the folder that gets EFI/; an earlier run's is kept when it is right

	before func(rel string) // a test acts just before a file is written
}

// maker is one run. Everything it makes is in dir until it is checked.
type maker struct {
	Config
	rep     *work.Report
	record  *record
	entries []entry
	bytes   map[string][]byte // a file's bytes by sha256
	total   int64             // the tree's bytes
	dir     string
}

// Make makes c.Out, or keeps it when an earlier run made it. It is there only when every entry is what the record says.
// It has three counted phases.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	m := &maker{Config: c, rep: rep, bytes: map[string][]byte{}}
	defer func() {
		var s *work.Stop
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case !errors.As(err, &s):
			err = apple27.Failed(what, err)
		}
	}()
	rep.Phases(3)
	if err := m.read(ctx); err != nil {
		return err
	}
	if ok, err := m.kept(ctx); ok || err != nil {
		return err
	}
	if err := m.gather(ctx); err != nil {
		return err
	}
	if m.dir, err = os.MkdirTemp(c.Work, "efi-"); err != nil {
		return err
	}
	if m.dir, err = filepath.Abs(m.dir); err != nil {
		return err
	}
	// Undo again at the job's end: after a fault in hao, or when something still held a file now.
	rep.Run().Undo("remove "+m.dir, func(context.Context) error { return os.RemoveAll(m.dir) })
	defer func() { _ = os.RemoveAll(m.dir) }()
	out := filepath.Join(m.dir, "tree")
	if err := m.write(ctx, out); err != nil {
		return err
	}
	m.rep.Phase("checking", m.total)
	if bad, err := m.differences(ctx, out); err != nil {
		return err
	} else if bad != nil {
		return &work.Stop{What: "the OpenCore files did not come out as this release expects", Why: bad[0], Left: "they were removed",
			Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: errors.New(strings.Join(bad, "; "))}
	}
	if err := os.Rename(out, c.Out); err != nil {
		return apple27.Failed("the OpenCore files could not be put in place", err)
	}
	rep.Note(fmt.Sprintf("%d files for %s, checked", m.files(), c.Name))
	return nil
}

func (m *maker) files() (n int) {
	for _, e := range m.entries {
		if !e.dir() {
			n++
		}
	}
	return n
}

// reader ends when the job does and counts what was read.
type reader struct {
	ctx   context.Context
	r     io.Reader
	count func(int64)
}

func (r *reader) Read(b []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, context.Cause(r.ctx)
	}
	n, err := r.r.Read(b)
	r.count(int64(n))
	return n, err
}

func sumOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// unusable is an input that is not what the release names.
func unusable(what, why string, err error) error {
	return &work.Stop{What: what + " cannot be used", Why: why, Left: nothingMade,
		Do: []string{"Start again: hao downloads the file again when it is not the right one."}, Err: err}
}

// faulty is a record that does not go with this hao or this target: nothing a person can repair on this Mac.
func faulty(why string, err error) error {
	return &work.Stop{What: "this release's list of OpenCore files cannot be used", Why: why, Left: nothingMade,
		Do: []string{"Send a report: it is a fault in this release of hao."}, Err: err}
}

// read checks the record and finds the target's tree in it. The first phase begins here: the record and the archives.
func (m *maker) read(ctx context.Context) error {
	st, err := os.Stat(m.Record)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxRecord {
		return unusable("the list of OpenCore files", "it could not be opened", errors.Join(err, fmt.Errorf("%s is not a file of a record's size", m.Record)))
	}
	raw, err := os.ReadFile(m.Record)
	if err != nil {
		return unusable("the list of OpenCore files", "it could not be read", err)
	}
	if got := sumOf(raw); got != m.RecordPin.SHA256 {
		return unusable("the list of OpenCore files", "it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", m.Record, got, m.RecordPin.SHA256))
	}
	m.record = &record{}
	if err := json.Unmarshal(raw, m.record); err != nil {
		return faulty("it cannot be read", err)
	}
	if m.record.Format != format {
		return faulty("it is written for another hao", fmt.Errorf("format %d, want %d", m.record.Format, format))
	}
	key := Key(m.Base, m.Name)
	t, ok := m.record.Trees[key]
	switch {
	case m.Base != BaseOCLP && m.Base != BaseTested:
		// base "user", a machine's own OpenCore, is that person's folder: no release can have recorded it
		return &work.Stop{What: "hao cannot make the OpenCore files of this target here", Why: fmt.Sprintf("its startup files are of the kind %q, which no release carries a list for", m.Base),
			Left: nothingMade, Do: []string{"Use the path that builds them with Python (hao create-installer)."}}
	case !ok:
		why := "this release has no list of OpenCore files for it"
		if refused := m.record.Refused[key]; refused != "" {
			why = "OpenCore Legacy Patcher made none for it when this release was cut: " + refused
		}
		return &work.Stop{What: "hao has no OpenCore files for " + m.Name, Why: why, Left: nothingMade,
			Do: []string{"Check the model's name. A Mac that OpenCore Legacy Patcher does not know gets the generic target."}}
	case t.Base != m.Base || !(len(t.Settings) == 0 && len(m.Settings) == 0 || reflect.DeepEqual(t.Settings, m.Settings)):
		return faulty("it was made with other OpenCore settings than this target asks for", fmt.Errorf("%s: recorded %v, asked %v", key, t.Settings, m.Settings))
	}
	if m.entries, err = m.record.entries(key); err != nil {
		return faulty("it is not whole", err)
	}
	for _, e := range m.entries {
		if !e.dir() {
			m.total += m.record.Blobs[e.SHA256].Size
		}
	}
	if m.total > maxTree {
		return faulty("it names more than a tree holds", fmt.Errorf("%d bytes", m.total))
	}
	return nil
}

// kept reports the tree of an earlier run that is there and right. Anything else at its place is refused: it is not this
// step's to delete.
func (m *maker) kept(ctx context.Context) (bool, error) {
	if _, err := os.Lstat(m.Out); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	m.rep.Phase("checking", m.total)
	bad, err := m.differences(ctx, m.Out)
	if err != nil {
		return false, err
	}
	if bad != nil {
		return false, &work.Stop{What: "the OpenCore files are in the way", Why: "what is at their place is not what this release expects (" + bad[0] + ")",
			Left: "nothing was changed", Do: []string{"Move " + m.Out + " away and start again."}, Err: errors.New(strings.Join(bad, "; "))}
	}
	m.rep.Keep()
	return true, nil
}

// wanted is what one archive is read for: its members by name with the sha256 each must have, and the same for the
// members of the zips it holds.
type wanted struct {
	direct map[string]string
	inside map[string]map[string]string
}

// gather reads the bytes of every file of the tree: the builder's own from the record, the others out of the archives.
// Each archive is its pinned sha256, and each file the sha256 the record gives it, or nothing is made.
func (m *maker) gather(ctx context.Context) error {
	need := map[string]*wanted{}
	for _, e := range m.entries {
		if e.dir() || m.bytes[e.SHA256] != nil {
			continue
		}
		b := m.record.Blobs[e.SHA256]
		if len(b.From) == 0 {
			data, _ := b.carried()
			if int64(len(data)) != b.Size || sumOf(data) != e.SHA256 {
				return faulty("it is not whole", fmt.Errorf("%s: the content the record holds is not %s", e.Path, e.SHA256))
			}
			m.bytes[e.SHA256] = data
			continue
		}
		w := need[b.From[0]]
		if w == nil {
			w = &wanted{map[string]string{}, map[string]map[string]string{}}
			need[b.From[0]] = w
		}
		names := w.direct
		if len(b.From) == 3 {
			if names = w.inside[b.From[1]]; names == nil {
				names = map[string]string{}
				w.inside[b.From[1]] = names
			}
		}
		last := b.From[len(b.From)-1]
		if other, ok := names[last]; ok && other != e.SHA256 {
			return faulty("it is not whole", fmt.Errorf("%s names two different files", strings.Join(b.From, ":")))
		}
		names[last] = e.SHA256
	}
	names := slices.Sorted(maps.Keys(need))
	var total int64
	for _, name := range names {
		a, ok := m.Archives[name]
		if !ok || a.Path == "" {
			return faulty("it names a download this hao does not know", fmt.Errorf("no archive %s", name))
		}
		if want := m.record.Archives[name].SHA256; a.Pin.SHA256 != want {
			return faulty("it was made from another "+filepath.Base(a.Path)+" than this release names", fmt.Errorf("%s: recorded %s, pinned %s", name, want, a.Pin.SHA256))
		}
		st, err := os.Stat(a.Path)
		if err != nil || !st.Mode().IsRegular() {
			return unusable(filepath.Base(a.Path), "it could not be opened", errors.Join(err, fmt.Errorf("%s is not a file", a.Path)))
		}
		total += st.Size()
	}
	m.rep.Phase("opening", total)
	for _, name := range names {
		a := m.Archives[name]
		m.rep.Item(filepath.Base(a.Path))
		sum, err := m.open(ctx, a.Path, m.record.Archives[name].Kind, need[name])
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			return unusable(filepath.Base(a.Path), "it could not be read", err)
		}
		if sum != a.Pin.SHA256 {
			return unusable(filepath.Base(a.Path), "it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", a.Path, sum, a.Pin.SHA256))
		}
	}
	for _, e := range m.entries {
		if !e.dir() && m.bytes[e.SHA256] == nil {
			return faulty("it names a file the downloads do not have", fmt.Errorf("%s: no %s with sha256 %s", e.Path, strings.Join(m.record.Blobs[e.SHA256].From, ":"), e.SHA256))
		}
	}
	return nil
}

// take keeps a member's bytes when they are the file the record names. A member that is not is left: the tree then
// lacks a file, which gather says.
func (m *maker) take(want string, r io.Reader) error {
	size := m.record.Blobs[want].Size
	data, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return err
	}
	if int64(len(data)) == size && sumOf(data) == want {
		if data == nil {
			data = []byte{}
		}
		m.bytes[want] = data
	}
	return nil
}

// open reads the archive at PATH once for the members W names and returns the whole file's sha256.
func (m *maker) open(ctx context.Context, path, kind string, w *wanted) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	whole := sha256.New()
	all := io.TeeReader(&reader{ctx, f, m.rep.Add}, whole)
	switch kind {
	case kindFile:
		if err := m.take(w.direct[""], all); err != nil {
			return "", err
		}
	case kindZip:
		// hashed first, then read through the same open file: what was checked is what is unpacked
		if _, err := io.CopyBuffer(io.Discard, all, make([]byte, 1<<20)); err != nil {
			return "", err
		}
		st, err := f.Stat()
		if err != nil {
			return "", err
		}
		if err := m.unzip(ctx, f, st.Size(), w.direct); err != nil {
			return "", err
		}
	case kindTar:
		for r := tar.NewReader(all); ; {
			h, err := r.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", err
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			want, inside := w.direct[h.Name], w.inside[h.Name]
			switch {
			case inside != nil:
				if h.Size > maxTree {
					return "", fmt.Errorf("%s: %s is %d bytes", path, h.Name, h.Size)
				}
				data, err := io.ReadAll(r)
				if err != nil {
					return "", err
				}
				if want != "" {
					if err := m.take(want, bytes.NewReader(data)); err != nil {
						return "", err
					}
				}
				if err := m.unzip(ctx, bytes.NewReader(data), int64(len(data)), inside); err != nil {
					return "", fmt.Errorf("%s: %w", h.Name, err)
				}
			case want != "":
				if err := m.take(want, r); err != nil {
					return "", err
				}
			}
		}
	default:
		return "", fmt.Errorf("the record gives %s the kind %q", path, kind)
	}
	if _, err := io.CopyBuffer(io.Discard, all, make([]byte, 1<<20)); err != nil { // an archive's padding belongs to its sha256
		return "", err
	}
	return hex.EncodeToString(whole.Sum(nil)), nil
}

// unzip takes the members NAMES asks for out of a zip.
func (m *maker) unzip(ctx context.Context, from io.ReaderAt, size int64, names map[string]string) error {
	z, err := zip.NewReader(from, size)
	if err != nil {
		return err
	}
	for _, f := range z.File {
		want := names[f.Name]
		if want == "" || f.FileInfo().IsDir() {
			continue
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		err = m.take(want, r)
		if err := errors.Join(err, r.Close()); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

// write makes the tree at OUT. Folders get their modes last, so that one this user may not write to can still be filled.
func (m *maker) write(ctx context.Context, out string) error {
	m.rep.Phase("writing", m.total)
	if err := os.Mkdir(out, 0o755); err != nil {
		return err
	}
	for _, e := range m.entries {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		name := filepath.Join(out, filepath.FromSlash(e.Path))
		if e.dir() {
			if err := os.Mkdir(name, 0o700); err != nil {
				return err
			}
			continue
		}
		m.rep.Item(e.Path)
		if m.before != nil {
			m.before(e.Path)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = m.rep.Writer(f).Write(m.bytes[e.SHA256])
		// the mode is set, not left to this person's umask
		if err := errors.Join(err, f.Chmod(e.Mode), f.Close()); err != nil {
			return err
		}
	}
	for _, e := range slices.Backward(m.entries) {
		if e.dir() {
			if err := os.Chmod(filepath.Join(out, filepath.FromSlash(e.Path)), e.Mode); err != nil {
				return err
			}
		}
	}
	return os.Chmod(out, 0o755)
}

// differences reads the tree at TOP from the disk and says where it is not the record's: an entry more or less, a kind, a
// mode, a sha256. None means the tree is the one OpenCore Legacy Patcher's builder made.
func (m *maker) differences(ctx context.Context, top string) (bad []string, err error) {
	st, err := os.Lstat(top)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{top + " is not a folder"}, nil
	}
	want := map[string]entry{}
	for _, e := range m.entries {
		want[e.Path] = e
	}
	seen := map[string]bool{}
	err = filepath.WalkDir(top, func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == top {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		rel, _ := filepath.Rel(top, name)
		rel = filepath.ToSlash(rel)
		e, ok := want[rel]
		st, err := d.Info()
		switch {
		case err != nil:
			return err
		case !ok:
			bad = append(bad, rel+" is not in the list")
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case !d.IsDir() && !d.Type().IsRegular(), d.IsDir() != e.dir():
			bad = append(bad, rel+" is not the kind of entry the list names")
			return nil
		}
		seen[rel] = true
		if st.Mode().Perm() != e.Mode || st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			bad = append(bad, fmt.Sprintf("%s has the mode %o, not %o", rel, st.Mode().Perm(), e.Mode))
		}
		if e.dir() {
			return nil
		}
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.CopyBuffer(h, &reader{ctx, f, m.rep.Add}, make([]byte, 1<<20)); err != nil {
			return err
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != e.SHA256 {
			bad = append(bad, fmt.Sprintf("%s has the sha256 %s, not %s", rel, got, e.SHA256))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, e := range m.entries {
		if !seen[e.Path] && !slices.ContainsFunc(bad, func(s string) bool { return strings.HasPrefix(s, e.Path+" ") }) {
			bad = append(bad, e.Path+" is missing")
		}
	}
	return bad, nil
}
