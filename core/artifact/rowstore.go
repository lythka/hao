package artifact

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/lythka/hao/core/work"
)

// DirRow is a stdlib-only RowHandle backed by a local file or directory.
// It uses the same tree-hash format as plan/place so producer tests and standalone
// callers can verify rows without importing plan/place.
type DirRow struct {
	RowName   string
	RowPath   string
	RowSHA256 string
	Without   []string
}

func (r DirRow) Name() string   { return r.RowName }
func (r DirRow) Path() string   { return r.RowPath }
func (r DirRow) SHA256() string { return r.RowSHA256 }

func (r DirRow) At(p string) RowHandle {
	r.RowPath = p
	return r
}

func (r DirRow) Check(ctx context.Context, count func(int64)) error {
	if r.RowSHA256 == "-" {
		return nil
	}
	if _, err := os.Stat(r.RowPath); err != nil {
		return fmt.Errorf("%s is not there (%s)", r.RowPath, r.RowName)
	}
	got, err := r.HashKnown(ctx, r.RowPath, nil, count)
	if err != nil {
		return err
	}
	if got != r.RowSHA256 {
		return fmt.Errorf("%s is not %s (%s): got %s", r.RowPath, r.RowSHA256, r.RowName, got)
	}
	return nil
}

func (r DirRow) HashKnown(ctx context.Context, p string, known map[string]string, count func(int64)) (string, error) {
	return HashRowPath(ctx, p, r.Without, known, count)
}

func (r DirRow) Complete(rel, from string) error {
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("%s is not a path inside the row %s", rel, r.RowName)
	}
	at := r.RowPath
	for _, part := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if part == "." {
			break
		}
		at = filepath.Join(at, part)
		st, err := os.Lstat(at)
		if err == nil && !st.IsDir() {
			return fmt.Errorf("%s is not a folder", at)
		}
		if err != nil {
			if err := errors.Join(os.Mkdir(at, 0o755), os.Chmod(at, 0o755)); err != nil {
				return err
			}
		}
	}
	to := filepath.Join(r.RowPath, rel)
	if err := os.RemoveAll(to); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// MapRowStore is an in-memory RowStore keyed by row name.
type MapRowStore map[string]DirRow

func (s MapRowStore) Find(name string) (RowHandle, bool) {
	r, ok := s[name]
	if !ok {
		return nil, false
	}
	return r, true
}

type dirRowEntry struct {
	rel  string
	mode uint32
	body string
}

func coversPath(paths []string, rel string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return rel == p || strings.HasPrefix(rel, strings.TrimRight(p, "/")+"/")
	})
}

// HashRowPath hashes a single file or directory tree using hao's canonical row hash format.
func HashRowPath(ctx context.Context, top string, without []string, known map[string]string, count func(int64)) (string, error) {
	st, err := os.Stat(top)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return work.HashFile(ctx, nil, top, count)
	}
	var entries []dirRowEntry
	var walk func(dir string) error
	walk = func(dir string) error {
		names, err := os.ReadDir(filepath.Join(top, dir))
		if err != nil {
			return err
		}
		var below []string
		for _, n := range names {
			rel := filepath.Join(dir, n.Name())
			full := filepath.Join(top, rel)
			fi, err := os.Lstat(full)
			if err != nil {
				return err
			}
			var mode uint32
			if raw, ok := fi.Sys().(*syscall.Stat_t); ok {
				mode = uint32(raw.Mode) & 0o7777
			} else {
				mode = uint32(fi.Mode().Perm())
			}
			if fi.IsDir() {
				below = append(below, rel)
			}
			if coversPath(without, rel) {
				continue
			}
			e := dirRowEntry{rel: rel, mode: mode}
			switch {
			case fi.IsDir():
				e.body = "dir"
			case fi.Mode()&fs.ModeSymlink != 0:
				target, err := os.Readlink(full)
				if err != nil {
					return err
				}
				e.body = "link " + target
			case fi.Mode().IsRegular():
			default:
				return fmt.Errorf("%s: not a file, folder or symlink", full)
			}
			entries = append(entries, e)
		}
		for _, d := range below {
			if err := walk(d); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(""); err != nil {
		return "", err
	}
	h := sha256.New()
	for _, e := range entries {
		body := e.body
		if body == "" {
			sum, ok := known[e.rel]
			if !ok {
				sum, err = work.HashFile(ctx, nil, filepath.Join(top, e.rel), count)
				if err != nil {
					return "", err
				}
			}
			body = "file " + sum
		}
		work.TreeHashLine(h, e.rel, e.mode, body)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var reWithout = regexp.MustCompile(`^#\s*hash:\s*without\s+(\S.*?)\s*$`)

// OpenPinStore loads the release/inputs pin rows for assembly under top into a stdlib-only MapRowStore.
func OpenPinStore(top, assembly string) (MapRowStore, error) {
	top, err := filepath.Abs(top)
	if err != nil {
		return nil, err
	}
	var a struct {
		Golden string `json:"golden_build"`
		Donor  string `json:"donor_build"`
	}
	b, err := os.ReadFile(filepath.Join(top, "release", "assemblies", assembly+".json"))
	if err == nil {
		err = json.Unmarshal(b, &a)
	}
	if err != nil {
		return nil, err
	}
	store := MapRowStore{}
	for _, d := range []string{"golden/" + a.Golden, a.Donor, "common"} {
		dir := filepath.Join(top, "release", "inputs", d)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, ent := range entries {
			if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			if _, exists := store[ent.Name()]; exists {
				continue
			}
			r, err := readPinFile(top, ent.Name(), filepath.Join(dir, ent.Name()))
			if err != nil {
				return nil, err
			}
			store[ent.Name()] = r
		}
	}
	return store, nil
}

func readPinFile(top, name, file string) (DirRow, error) {
	f, err := os.Open(file)
	if err != nil {
		return DirRow{}, err
	}
	defer f.Close()
	r := DirRow{RowName: name}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if m := reWithout.FindStringSubmatch(line); m != nil {
				part := m[1]
				if idx := strings.Index(part, "#"); idx >= 0 {
					part = strings.TrimSpace(part[:idx])
				}
				for _, w := range strings.Fields(part) {
					r.Without = append(r.Without, w)
				}
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return DirRow{}, fmt.Errorf("%s: bad pin line %q", file, line)
		}
		r.RowSHA256 = fields[0]
		p := fields[1]
		if !filepath.IsAbs(p) {
			p = filepath.Join(top, p)
		}
		r.RowPath = p
		break
	}
	return r, sc.Err()
}
