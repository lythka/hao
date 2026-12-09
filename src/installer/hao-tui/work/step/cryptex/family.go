package cryptex

import (
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// A rebuilt shared-cache family: the spec that pins it, its checks, and the builder's store of verified families
// (tools/hao/src/cachebuild.py configuration and verify_family, and the recipe's family_store.py).

// Halt is a refusal of the cache rebuild with the exit status its script gave: 2 usage, 3 space, 4 a hash or
// record that differs, 5 refused.
type Halt struct {
	Text string
	Why  string
	Code int
}

func (h *Halt) Error() string {
	if h.Why != "" {
		return h.Text + ": " + h.Why
	}
	return h.Text
}

func halt(code int, format string, a ...any) *Halt {
	return &Halt{Text: fmt.Sprintf(format, a...), Code: code}
}

// metadataFiles are the producer's records beside the cache files; the fold reads them.
var metadataFiles = []string{"build.json", "provider-provenance.json", "retired-roots.txt"}

// nativeRoles are the pinned roles a release stages for the standalone C++ cache-rebuild worker (zero Python).
var nativeRoles = []string{
	"worker", "generator", "objc_writer", "swift_table_writer", "swift_conformance_writer",
	"relocate", "runtime_object", "witness_template", "llvm_disasm",
}

// Spec is the release's record of the cache rebuild (config.json), checked.
type Spec struct {
	doc      *pyjson.Object
	Build    string
	Source   string // the UUID of the cache the family is built from, as macOS writes one
	UUID     string // the family's
	Files    map[string]string
	Rows     map[string]string
	Features string
	Space    int64
}

var (
	wordOnly  = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	cacheName = regexp.MustCompile(`^dyld_shared_cache_x86_64(?:\.[A-Za-z0-9_-]+)*$`)
	hex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	guestRole = regexp.MustCompile(`^guest_[a-z0-9_]+$`)
	feature   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	uuidForm  = regexp.MustCompile(`^[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}$`)
)

// canonUUID is TEXT as a UUID in macOS's lower-case form; ok false when it is none.
func canonUUID(text string) (string, bool) {
	text = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(text, "urn:uuid:"), "{"), "}")
	if !uuidForm.MatchString(text) {
		return "", false
	}
	h := strings.ToLower(strings.ReplaceAll(text, "-", ""))
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], true
}

// ReadSpec checks the rebuild record DATA as the release's reader does.
func ReadSpec(data []byte) (*Spec, error) {
	v, err := pyjson.Decode(data)
	doc, ok := v.(*pyjson.Object)
	if err != nil || !ok {
		return nil, halt(5, "this release has no user cache rebuild")
	}
	if n, ok := doc.Int("format"); !ok || n != 1 {
		return nil, halt(5, "this release has no user cache rebuild")
	}
	for _, k := range []string{"build", "source_cache_uuid", "cache_uuid", "files", "rows", "features", "space_bytes"} {
		if !doc.Has(k) {
			return nil, halt(4, "incomplete cache rebuild release record")
		}
	}
	s := &Spec{doc: doc, Files: map[string]string{}, Rows: map[string]string{}}
	if s.Build, ok = doc.Get("build").(string); !ok || !wordOnly.MatchString(s.Build) {
		return nil, halt(4, "invalid System build in release")
	}
	for key, to := range map[string]*string{"source_cache_uuid": &s.Source, "cache_uuid": &s.UUID} {
		text, _ := doc.Get(key).(string)
		if *to, ok = canonUUID(text); !ok {
			return nil, halt(4, "invalid cache UUID in release")
		}
	}
	files := doc.Obj("files")
	if files == nil || !files.Has(cachefix.Stem) {
		return nil, halt(4, "missing cache family hashes in release")
	}
	for _, name := range files.Keys() {
		digest, ok := files.Get(name).(string)
		if !ok || !cacheName.MatchString(name) || !hex64.MatchString(digest) {
			return nil, halt(4, "invalid cache family hash entry")
		}
		s.Files[name] = digest
	}
	rows := doc.Obj("rows")
	if rows == nil || !rows.Has("catalog") {
		return nil, halt(4, "invalid cache rebuild asset rows")
	}
	used := map[string]bool{}
	for _, role := range rows.Keys() {
		row, ok := rows.Get(role).(string)
		if !ok || role != "builder" && role != "catalog" && !slices.Contains(nativeRoles, role) && !guestRole.MatchString(role) {
			return nil, halt(4, "invalid cache rebuild asset rows")
		}
		s.Rows[role], used[row] = row, true
	}
	if !rows.Has("builder") && !s.HasNativeWorker() {
		return nil, halt(4, "invalid cache rebuild asset rows")
	}
	if len(used) != len(s.Rows) {
		return nil, halt(4, "cache builder, catalog and guest catalogs must use separate rows")
	}
	if s.Space, ok = doc.Int("space_bytes"); !ok || s.Space < 38_000_000_000 {
		return nil, halt(4, "invalid cache rebuild space budget")
	}
	if s.Features, ok = doc.Get("features").(string); !ok || !feature.MatchString(s.Features) {
		return nil, halt(4, "invalid cache feature name")
	}
	return s, nil
}

// HasNativeWorker reports whether the spec stages the native cache-rebuild worker and every pinned helper it needs.
func (s *Spec) HasNativeWorker() bool {
	for _, role := range nativeRoles {
		if s.Rows[role] == "" {
			return false
		}
	}
	return s.Rows["catalog"] != ""
}

// roles are the spec's rows by role, in order.
func (s *Spec) roles() []string {
	out := make([]string, 0, len(s.Rows))
	for r := range s.Rows {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// cacheIdentity is the UUID in the header of the dyld cache file at PATH.
func cacheIdentity(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", &Halt{Text: "cannot read the dyld cache: " + path, Why: err.Error(), Code: 4}
	}
	defer f.Close()
	b := make([]byte, 104)
	if _, err := io.ReadFull(f, b); err != nil || !strings.HasPrefix(string(b), "dyld_v1") {
		return "", halt(4, "not a dyld cache: %s", path)
	}
	h := hex.EncodeToString(b[88:104])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

// regular says PATH is a file and no link.
func regular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

// checkFamily checks the family in DIR against the spec: exactly its files, each a file, and its UUID. Their sha256
// is checked while they are copied into the image.
func (s *Spec) checkFamily(dir string) ([]string, error) {
	found, err := cacheFiles(dir)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(found, slices.Sorted(mapKeys(s.Files))) {
		return nil, halt(4, "rebuilt cache file list differs from the release")
	}
	if id, err := cacheIdentity(filepath.Join(dir, cachefix.Stem)); err != nil {
		return nil, err
	} else if id != s.UUID {
		return nil, halt(4, "rebuilt cache UUID differs from the release")
	}
	return found, nil
}

// pinned is the sha256 of a .pin file: a copy of an input row, comments, then SHA256 PATH.
func pinned(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) > 0 && !strings.HasPrefix(line, "#") {
			return f[0], nil
		}
	}
	return "", fmt.Errorf("%s names no sha256", path)
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
