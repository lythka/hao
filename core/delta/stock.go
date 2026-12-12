package delta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// StockEntry describes a single file or symlink in a pristine stock part tree.
type StockEntry struct {
	Path   string    `json:"path"`
	Kind   EntryKind `json:"kind"`
	SHA256 string    `json:"sha256,omitempty"`
	Target string    `json:"target,omitempty"`
	Size   int64     `json:"size,omitempty"`
	Mode   string    `json:"mode,omitempty"`
}

// StockManifest is a deterministic content snapshot of a part's filesystem tree.
type StockManifest struct {
	Schema  int          `json:"schema"`
	Part    Part         `json:"part"`
	OSBuild string       `json:"os_build,omitempty"`
	Digest  string       `json:"digest,omitempty"`
	Entries []StockEntry `json:"entries"`

	indexOnce sync.Once
	byPath    map[string]StockEntry
}

// Lookup returns the StockEntry for relPath, if present.
func (m *StockManifest) Lookup(relPath string) (StockEntry, bool) {
	if m == nil {
		return StockEntry{}, false
	}
	m.indexOnce.Do(func() {
		m.byPath = make(map[string]StockEntry, len(m.Entries))
		for _, e := range m.Entries {
			m.byPath[e.Path] = e
		}
	})
	e, ok := m.byPath[relPath]
	return e, ok
}

// Canonicalize sorts entries and computes the manifest's overall SHA-256 Digest.
func (m *StockManifest) Canonicalize() {
	if m.Schema == 0 {
		m.Schema = SchemaVersion
	}
	if m.Entries == nil {
		m.Entries = []StockEntry{}
	}
	slices.SortFunc(m.Entries, func(a, b StockEntry) int {
		return strings.Compare(a.Path, b.Path)
	})
	type digestView struct {
		Schema  int          `json:"schema"`
		Part    Part         `json:"part"`
		OSBuild string       `json:"os_build,omitempty"`
		Entries []StockEntry `json:"entries"`
	}
	raw, _ := json.Marshal(digestView{
		Schema:  m.Schema,
		Part:    m.Part,
		OSBuild: m.OSBuild,
		Entries: m.Entries,
	})
	sum := sha256.Sum256(raw)
	m.Digest = hex.EncodeToString(sum[:])
}

// DefaultIgnorePrefixes are macOS volume-metadata prefixes excluded from stock/checkpoint diffs.
var DefaultIgnorePrefixes = []string{
	".Spotlight-V100",
	".fseventsd",
	".DocumentRevisions-V100",
	".TemporaryItems",
	".Trashes",
	".VolumeIcon.icns",
}

func isIgnored(rel string, ignore []string) bool {
	for _, prefix := range ignore {
		p := strings.Trim(prefix, "/")
		if p == "" {
			continue
		}
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// SnapshotRoot walks rootDir without following symlinks and builds a canonical StockManifest.
// Regular files are hashed concurrently using a bounded worker pool.
func SnapshotRoot(ctx context.Context, part Part, osBuild, rootDir string, ignore []string) (*StockManifest, error) {
	if !ValidPart(part) {
		return nil, fmt.Errorf("unknown part %q", part)
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(absRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", absRoot)
	}

	type workItem struct {
		rel  string
		full string
		mode fs.FileMode
		size int64
	}
	var files []workItem
	var entries []StockEntry

	err = filepath.WalkDir(absRoot, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if full == absRoot {
			return nil
		}
		rel, err := filepath.Rel(absRoot, full)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if isIgnored(rel, ignore) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		typ := d.Type()
		if typ.IsDir() {
			return nil
		}
		if typ&fs.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			if err != nil {
				return fmt.Errorf("readlink %s: %w", rel, err)
			}
			entries = append(entries, StockEntry{
				Path:   rel,
				Kind:   KindSymlink,
				Target: target,
			})
			return nil
		}
		if !typ.IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, workItem{
			rel:  rel,
			full: full,
			mode: fi.Mode(),
			size: fi.Size(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(files) > 0 {
		hashed := make([]StockEntry, len(files))
		workers := min(max(runtime.GOMAXPROCS(0), 1), 8, len(files))
		jobs := make(chan int, len(files))
		for i := range files {
			jobs <- i
		}
		close(jobs)

		var firstErr error
		var errMu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				buf := make([]byte, 128<<10)
				for idx := range jobs {
					if ctx.Err() != nil {
						return
					}
					it := files[idx]
					sum, err := hashFileBuf(it.full, buf)
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = fmt.Errorf("hash %s: %w", it.rel, err)
						}
						errMu.Unlock()
						return
					}
					hashed[idx] = StockEntry{
						Path:   it.rel,
						Kind:   KindFile,
						SHA256: sum,
						Size:   it.size,
						Mode:   PermissionMode(it.mode),
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries = append(entries, hashed...)
	}

	m := &StockManifest{
		Schema:  SchemaVersion,
		Part:    part,
		OSBuild: osBuild,
		Entries: entries,
	}
	m.Canonicalize()
	return m, nil
}

func hashFileBuf(path string, buf []byte) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WriteStockFile atomically writes m as canonical JSON.
func (m *StockManifest) WriteStockFile(path string) error {
	m.Canonicalize()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return err
	}
	return writeAtomic(path, buf.Bytes())
}

// ReadStockFile loads and validates a StockManifest JSON file.
func ReadStockFile(path string) (*StockManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m StockManifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse stock manifest %s: %w", path, err)
	}
	if m.Schema != SchemaVersion {
		return nil, fmt.Errorf("%s: unsupported schema %d", path, m.Schema)
	}
	if !ValidPart(m.Part) {
		return nil, fmt.Errorf("%s: unknown part %q", path, m.Part)
	}
	if m.Digest != "" {
		want := m.Digest
		m.Canonicalize()
		if m.Digest != want {
			return nil, errors.New(path + ": stock manifest digest mismatch")
		}
	}
	return &m, nil
}

// PermissionMode formats the full 12-bit POSIX mode including setuid/setgid/sticky bits.
func PermissionMode(m fs.FileMode) string {
	bits := m.Perm()
	if m&fs.ModeSetuid != 0 {
		bits |= 04000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 02000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 01000
	}
	return fmt.Sprintf("%04o", bits)
}
