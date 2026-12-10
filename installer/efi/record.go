package efi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// format is the record this package reads (pipeline/efi-record FORMAT).
const format = 1

// The kinds of archive a record names.
const (
	kindTar  = "tar"  // files, and zips whose members are files
	kindZip  = "zip"  // files
	kindFile = "file" // the file itself
)

// record is what pipeline/efi-record make wrote when the release was cut.
type record struct {
	Format   int `json:"format"`
	Archives map[string]struct {
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
		Kind   string `json:"kind"`
	} `json:"archives"`
	Blobs   map[string]blob    `json:"blobs"`   // by sha256
	Parts   map[string][]entry `json:"parts"`   // by id: the entries below the place a tree hangs the part
	Trees   map[string]tree    `json:"trees"`   // by key: "oclp/MODEL", "qemu_reference/TARGET"
	Refused map[string]string  `json:"refused"` // by key: why OCLP's builder made no tree
}

// blob is one file's bytes: where an archive has them, or the bytes when the builder made them.
type blob struct {
	Size   int64    `json:"size"`
	From   []string `json:"from"` // archive, member, and the member of that zip
	Text   *string  `json:"text"`
	Base64 *string  `json:"base64"`
}

// carried are the bytes of a blob the record holds itself.
func (b blob) carried() ([]byte, error) {
	switch {
	case b.Text != nil:
		return []byte(*b.Text), nil
	case b.Base64 != nil:
		return base64.StdEncoding.DecodeString(*b.Base64)
	}
	return nil, errors.New("no content")
}

type tree struct {
	Base     string            `json:"base"`
	Model    string            `json:"model"`
	Settings map[string]any    `json:"settings"`
	Parts    map[string]string `json:"parts"` // where a part hangs ("" is the tree itself): its id
}

// entry is a folder (no sha256) or a file of a tree.
type entry struct {
	Path   string
	Mode   fs.FileMode
	SHA256 string
}

func (e entry) dir() bool { return e.SHA256 == "" }

// UnmarshalJSON reads [path, mode, sha256 or null].
func (e *entry) UnmarshalJSON(b []byte) error {
	var mode uint32
	var sum *string
	raw := []any{&e.Path, &mode, &sum}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if len(raw) != 3 {
		return fmt.Errorf("an entry has %d values, not 3", len(raw))
	}
	e.Mode, e.SHA256 = fs.FileMode(mode), ""
	if sum != nil {
		e.SHA256 = *sum
	}
	return nil
}

// Key names the tree of a target in a record: OCLP's build for a model, or the reviewed target that starts from the
// tested OpenCore tree.
func Key(base, name string) string { return base + "/" + name }

// entries are the tree's folders and files in the order they are made: a folder before what it holds. Everything a
// record could say wrong is refused here, before anything is written.
func (r *record) entries(key string) ([]entry, error) {
	t := r.Trees[key]
	var out []entry
	for at, id := range t.Parts {
		part, ok := r.Parts[id]
		if !ok {
			return nil, fmt.Errorf("the record has no part %s", id)
		}
		for _, e := range part {
			e.Path = path.Join(at, e.Path)
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b entry) int { return strings.Compare(a.Path, b.Path) })
	dirs := map[string]bool{".": true}
	for i, e := range out {
		switch {
		case e.Path == "." || e.Path != path.Clean(e.Path) || !filepath.IsLocal(e.Path) || strings.ContainsAny(e.Path, "\\\x00"):
			return nil, fmt.Errorf("the record names %q, which is not a path inside the tree", e.Path)
		case i > 0 && out[i-1].Path == e.Path:
			return nil, fmt.Errorf("the record names %s twice", e.Path)
		case !dirs[path.Dir(e.Path)]:
			return nil, fmt.Errorf("the record names %s without its folder", e.Path)
		case e.Mode&^0o777 != 0 || e.Mode&0o600 != 0o600 || e.dir() && e.Mode&0o100 == 0: // this user makes and reads it
			return nil, fmt.Errorf("the record gives %s the mode %o", e.Path, e.Mode)
		case e.dir():
			dirs[e.Path] = true
			continue
		}
		b, ok := r.Blobs[e.SHA256]
		switch {
		case !ok || len(e.SHA256) != 64 || b.Size < 0:
			return nil, fmt.Errorf("the record does not say what %s is", e.Path)
		case len(b.From) == 0:
			if _, err := b.carried(); err != nil {
				return nil, fmt.Errorf("the record does not hold %s: %w", e.Path, err)
			}
		case len(b.From) > 3 || len(b.From) < 2:
			return nil, fmt.Errorf("the record does not say where %s is", e.Path)
		default:
			a, ok := r.Archives[b.From[0]]
			if !ok || len(a.SHA256) != 64 || len(b.From) == 3 && a.Kind != kindTar || a.Kind == kindFile && b.From[1] != "" {
				return nil, fmt.Errorf("the record does not say which archive has %s", e.Path)
			}
		}
	}
	return out, nil
}
