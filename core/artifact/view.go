package artifact

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lythka/hao/core/delta"
)

// View is a read-only handle over a directory tree, mounted snapshot, or in-memory fixture.
// Producers read inputs exclusively through Views and write outputs only to their private staging area.
type View interface {
	Name() string
	Open(rel string) (fs.File, error)
	ReadFile(rel string) ([]byte, error)
	Stat(rel string) (fs.FileInfo, error)
	ReadLink(rel string) (string, error)
	// Path returns the backing host path when backed by a local directory, or "" for in-memory views.
	Path() string
	// Root returns the *os.Root when backed by a local directory, or nil for in-memory views.
	Root() *os.Root
	Close() error
}

// DirView is a View backed by an *os.Root (confined to a single directory tree).
type DirView struct {
	name  string
	path  string
	root  *os.Root
	owned bool
}

// OpenDirView opens dir as a confined read-only DirView.
func OpenDirView(name, dir string) (*DirView, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	return &DirView{name: name, path: abs, root: r, owned: true}, nil
}

// WrapRoot wraps an already-open *os.Root as a non-owning DirView (Close does not close r).
func WrapRoot(name string, r *os.Root) *DirView {
	if r == nil {
		return &DirView{name: name}
	}
	return &DirView{name: name, path: r.Name(), root: r, owned: false}
}

func (v *DirView) Name() string   { return v.name }
func (v *DirView) Path() string   { return v.path }
func (v *DirView) Root() *os.Root { return v.root }

func (v *DirView) Open(rel string) (fs.File, error) {
	if v.root == nil {
		return nil, fs.ErrNotExist
	}
	return v.root.Open(rel)
}

func (v *DirView) ReadFile(rel string) ([]byte, error) {
	if v.root == nil {
		return nil, fs.ErrNotExist
	}
	f, err := v.root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (v *DirView) Stat(rel string) (fs.FileInfo, error) {
	if v.root == nil {
		return nil, fs.ErrNotExist
	}
	return v.root.Lstat(rel)
}

func (v *DirView) ReadLink(rel string) (string, error) {
	if v.root == nil {
		return "", fs.ErrNotExist
	}
	return v.root.Readlink(rel)
}

func (v *DirView) Close() error {
	if v.owned && v.root != nil {
		err := v.root.Close()
		v.root = nil
		return err
	}
	return nil
}

// MapFile is an entry in an in-memory MapView.
type MapFile struct {
	Data    []byte
	Mode    fs.FileMode
	ModTime time.Time
	Target  string // non-empty for symlink
}

// MapView is an in-memory read-only View for unit and poisoned-identity tests.
type MapView struct {
	name  string
	files map[string]MapFile
}

// NewMapView constructs an in-memory read-only View from a relative-path map.
func NewMapView(name string, files map[string]MapFile) *MapView {
	cp := make(map[string]MapFile, len(files))
	for k, v := range files {
		clean := strings.TrimPrefix(k, "/")
		cp[clean] = v
	}
	return &MapView{name: name, files: cp}
}

func (m *MapView) Name() string   { return m.name }
func (m *MapView) Path() string   { return "" }
func (m *MapView) Root() *os.Root { return nil }
func (m *MapView) Close() error   { return nil }

// ContentDigest returns a deterministic SHA-256 digest over all paths, targets,
// modes, and file bytes in m (strictly ignoring ModTime).
func (m *MapView) ContentDigest() (Digest, error) {
	type entry struct {
		Path   string `json:"path"`
		Mode   uint32 `json:"mode"`
		Target string `json:"target,omitempty"`
		Hash   Digest `json:"hash,omitempty"`
	}
	keys := make([]string, 0, len(m.files))
	for k := range m.files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	list := make([]entry, 0, len(keys))
	for _, k := range keys {
		mf := m.files[k]
		e := entry{Path: k, Mode: uint32(mf.Mode.Perm()), Target: mf.Target}
		if mf.Target == "" {
			e.Hash = DigestBytes(mf.Data)
		}
		list = append(list, e)
	}
	return DigestJSON(list)
}

func (m *MapView) Open(rel string) (fs.File, error) {
	clean := strings.TrimPrefix(rel, "/")
	mf, ok := m.files[clean]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: rel, Err: fs.ErrNotExist}
	}
	return &memFile{name: filepath.Base(clean), mf: mf, r: bytes.NewReader(mf.Data)}, nil
}

func (m *MapView) ReadFile(rel string) ([]byte, error) {
	clean := strings.TrimPrefix(rel, "/")
	mf, ok := m.files[clean]
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: rel, Err: fs.ErrNotExist}
	}
	if mf.Target != "" {
		return nil, fmt.Errorf("%s is a symlink", rel)
	}
	return append([]byte(nil), mf.Data...), nil
}

func (m *MapView) Stat(rel string) (fs.FileInfo, error) {
	clean := strings.TrimPrefix(rel, "/")
	mf, ok := m.files[clean]
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: rel, Err: fs.ErrNotExist}
	}
	return memInfo{name: filepath.Base(clean), mf: mf}, nil
}

func (m *MapView) ReadLink(rel string) (string, error) {
	clean := strings.TrimPrefix(rel, "/")
	mf, ok := m.files[clean]
	if !ok {
		return "", &fs.PathError{Op: "readlink", Path: rel, Err: fs.ErrNotExist}
	}
	if mf.Target == "" {
		return "", errors.New("not a symlink")
	}
	return mf.Target, nil
}

type memFile struct {
	name string
	mf   MapFile
	r    *bytes.Reader
}

func (f *memFile) Stat() (fs.FileInfo, error) { return memInfo{name: f.name, mf: f.mf}, nil }
func (f *memFile) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *memFile) Close() error               { return nil }

type memInfo struct {
	name string
	mf   MapFile
}

func (i memInfo) Name() string { return i.name }
func (i memInfo) Size() int64  { return int64(len(i.mf.Data)) }
func (i memInfo) Mode() fs.FileMode {
	if i.mf.Target != "" {
		return fs.ModeSymlink | 0o777
	}
	if i.mf.Mode == 0 {
		return 0o644
	}
	return i.mf.Mode
}
func (i memInfo) ModTime() time.Time { return i.mf.ModTime }
func (i memInfo) IsDir() bool        { return i.mf.Mode.IsDir() }
func (i memInfo) Sys() any           { return nil }

// Pin is a content-addressed pin (SHA-256 + optional size for progress reporting).
type Pin struct {
	SHA256 string
	Size   int64
}

// RowHandle is a verified input/output row handle decoupled from internal/image/place.
type RowHandle interface {
	Name() string
	Path() string
	SHA256() string
	At(path string) RowHandle
	Check(ctx context.Context, count func(int64)) error
	HashKnown(ctx context.Context, path string, known map[string]string, count func(int64)) (string, error)
	Complete(rel, from string) error
}

// RowStore is the minimal read/write interface over a verified input row tree.
type RowStore interface {
	Find(name string) (RowHandle, bool)
}

// PlainPath validates a canonical relative path (re-exported from delta.PlainPath).
func PlainPath(p string) bool { return delta.PlainPath(p) }
