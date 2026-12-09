package cryptex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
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
	if rows == nil || !rows.Has("builder") || !rows.Has("catalog") {
		return nil, halt(4, "invalid cache rebuild asset rows")
	}
	used := map[string]bool{}
	for _, role := range rows.Keys() {
		row, ok := rows.Get(role).(string)
		if !ok || role != "builder" && role != "catalog" && !guestRole.MatchString(role) {
			return nil, halt(4, "invalid cache rebuild asset rows")
		}
		s.Rows[role], used[row] = row, true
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

// VerifyFamily checks the family in DIR against the spec: exactly its files, its UUID, and the sha256 of each.
func (s *Spec) VerifyFamily(ctx context.Context, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var found []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), cachefix.Stem) {
			found = append(found, e.Name())
		}
	}
	want := make([]string, 0, len(s.Files))
	for n := range s.Files {
		want = append(want, n)
	}
	sort.Strings(want)
	if !slices.Equal(found, want) {
		return halt(4, "rebuilt cache file list differs from the release")
	}
	if id, err := cacheIdentity(filepath.Join(dir, cachefix.Stem)); err != nil {
		return err
	} else if id != s.UUID {
		return halt(4, "rebuilt cache UUID differs from the release")
	}
	for _, name := range want {
		path := filepath.Join(dir, name)
		if !regular(path) {
			return halt(4, "rebuilt cache SHA256 differs: %s", name)
		}
		if sum, err := fileSHA256(ctx, path); err != nil {
			return err
		} else if sum != s.Files[name] {
			return halt(4, "rebuilt cache SHA256 differs: %s", name)
		}
	}
	return nil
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

// FamilyStore is a builder build's store of verified families: in/KEY/ the entry the host staged, out/KEY/ a family
// offered back, result.json. A user's install has none and builds the family.
type FamilyStore struct {
	Folder string
	Key    string
	say    func(string, ...any)
	now    func() time.Time
	sleep  func(context.Context, time.Duration) error
}

const (
	hostPending = "HOST-PENDING" // in/: the host is building this family
	waitLimit   = 3600 * time.Second
)

// FamilyKey names everything that decides a family: the spec, the source inventory and the digests of the rows.
func FamilyKey(spec, inventory *pyjson.Object, digests map[string]string) string {
	assets := pyjson.New()
	for _, role := range slices.Sorted(mapKeys(digests)) {
		assets.Set(role, digests[role])
	}
	text := pyjson.Dumps(pyjson.New().Set("schema", 1).Set("spec", spec).Set("inventory", inventory).Set("assets", assets), -1, true)
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])[:24]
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

func (s *FamilyStore) result(outcome string, details *pyjson.Object) {
	record := pyjson.New().Set("key", s.Key).Set("outcome", outcome)
	text := ""
	if details != nil && len(details.Keys()) > 0 {
		for _, k := range details.Keys() {
			record.Set(k, details.Get(k))
		}
		text = string(pyjson.Dumps(details, -1, false))
	}
	// the outcome is for the host; a store that cannot take it does not stop the build
	_ = writeNew(filepath.Join(s.Folder, "result.json"), append(pyjson.Dumps(record, 2, true), '\n'), 0o644)
	s.say("shared-cache family store: %s %s %s", outcome, s.Key, text)
}

// wait waits while the host builds this family, up to an hour; then the family is built here.
func (s *FamilyStore) wait(ctx context.Context) (waited float64, was bool, err error) {
	pending := filepath.Join(s.Folder, "in", hostPending)
	exists := func() bool { _, err := os.Stat(pending); return err == nil }
	if !exists() {
		return 0, false, nil
	}
	started := s.now()
	last := started
	s.say("shared-cache family store: the host is building this family; waiting")
	for exists() && s.now().Sub(started) < waitLimit {
		if err := s.sleep(ctx, 15*time.Second); err != nil {
			return 0, true, err
		}
		if s.now().Sub(last) >= 300*time.Second {
			last = s.now()
			s.say("shared-cache family store: still waiting for the host (%d s)", int(s.now().Sub(started).Seconds()))
		}
	}
	if exists() {
		s.say("shared-cache family store: the host did not finish in %d s; building here", int(waitLimit.Seconds()))
	}
	return seconds(s.now().Sub(started)), true, nil
}

// familyNames are the files of a family folder; a link or a folder in it is refused.
func familyNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return nil, errors.New("a family holds regular files only: " + e.Name())
		}
		names = append(names, e.Name())
	}
	return names, nil
}

// copyHashed copies SOURCE to the new file TARGET, written through, and returns {sha256, size} of the copy.
func copyHashed(ctx context.Context, rep *work.Report, source, target string) (*pyjson.Object, error) {
	in, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(counting(rep, out), h), contextReader{ctx, in})
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return nil, err
	}
	return fileRecord(hex.EncodeToString(h.Sum(nil)), n), nil
}

// Restore copies the entry staged for this key into the new folder FAMILY and has VERIFY check it as a family that
// was built here. False, with FAMILY removed and the reason in result.json and the log, when there is none or it
// differs: then the family is built.
func (s *FamilyStore) Restore(ctx context.Context, rep *work.Report, family string, verify func(string) error) (bool, error) {
	waited, was, err := s.wait(ctx)
	if err != nil {
		return false, err
	}
	details := func() *pyjson.Object {
		o := pyjson.New()
		if was {
			o.Set("host_wait_seconds", waited)
		}
		return o
	}
	dir := filepath.Join(s.Folder, "in", s.Key)
	if st, err := os.Stat(filepath.Join(dir, "entry.json")); err != nil || !st.Mode().IsRegular() {
		s.result("miss", details())
		return false, nil
	}
	started := s.now()
	var origin any
	err = func() error {
		data, err := os.ReadFile(filepath.Join(dir, "entry.json"))
		if err != nil {
			return err
		}
		v, err := pyjson.Decode(data)
		entry, ok := v.(*pyjson.Object)
		if err != nil || !ok {
			return errors.New("entry.json is no JSON object")
		}
		if schema, ok := entry.Int("schema"); !ok || schema != 1 || entry.Str("key") != s.Key {
			return errors.New("entry does not match the key")
		}
		origin = entry.Get("origin")
		files := entry.Obj("files")
		names, err := familyNames(dir)
		if err != nil {
			return err
		}
		if files == nil || !slices.Equal(names, slices.Sorted(slices.Values(append(files.Keys(), "entry.json")))) {
			return errors.New("entry files differ from its record")
		}
		if err := os.Mkdir(family, 0o700); err != nil {
			return err
		}
		for _, name := range slices.Sorted(slices.Values(files.Keys())) {
			got, err := copyHashed(ctx, rep, filepath.Join(dir, name), filepath.Join(family, name))
			if err != nil {
				return err
			}
			if !pyjson.Equal(got, files.Get(name)) {
				return fmt.Errorf("%s is %s, the entry recorded %s", name, pyjson.Dumps(got, -1, false), pyjson.Dumps(files.Get(name), -1, false))
			}
		}
		return verify(family)
	}()
	if err != nil {
		if e := context.Cause(ctx); e != nil {
			return false, errors.Join(e, os.RemoveAll(family))
		}
		// any difference: what was copied is discarded and the family is built
		if e := os.RemoveAll(family); e != nil {
			return false, e
		}
		s.result("corrupt", pyjson.New().Set("reason", err.Error()).Set("action", "building the family"))
		return false, nil
	}
	d := pyjson.New().Set("seconds", seconds(s.now().Sub(started))).Set("origin", origin)
	if was {
		d.Set("host_wait_seconds", waited)
	}
	s.result("hit", d)
	return true, nil
}

// Offer copies a verified family into out/KEY/ with its record, for the host to check and keep. Failing to offer
// does not fail the build: the family is then built again next time.
func (s *FamilyStore) Offer(ctx context.Context, rep *work.Report, family string) bool {
	started := s.now()
	out := filepath.Join(s.Folder, "out")
	partial := filepath.Join(out, ".partial-"+s.Key)
	err := func() error {
		if err := os.Mkdir(out, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := os.RemoveAll(partial); err != nil {
			return err
		}
		if err := os.Mkdir(partial, 0o755); err != nil {
			return err
		}
		names, err := familyNames(family)
		if err != nil {
			return err
		}
		files := pyjson.New()
		for _, name := range names {
			got, err := copyHashed(ctx, rep, filepath.Join(family, name), filepath.Join(partial, name))
			if err != nil {
				return err
			}
			files.Set(name, got)
		}
		entry := pyjson.New().Set("schema", 1).Set("key", s.Key).Set("files", files).Set("origin", "builder")
		if err := os.WriteFile(filepath.Join(partial, "entry.json"), append(pyjson.Dumps(entry, 2, true), '\n'), 0o644); err != nil {
			return err
		}
		return os.Rename(partial, filepath.Join(out, s.Key))
	}()
	if err != nil {
		os.RemoveAll(partial)
		s.result("not stored", pyjson.New().Set("reason", err.Error()))
		return false
	}
	s.result("stored", pyjson.New().Set("seconds", seconds(s.now().Sub(started))))
	return true
}
