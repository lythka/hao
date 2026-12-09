package cryptex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// families is a developer build's store of built families, which saves that build the rebuild (the recipe's
// family_store.py is its host side): in/KEY/ a family the host staged, out/KEY/ one built here, result.json what
// happened. A release's kit has none; nothing of a user's install comes from here unchecked: a family from in/ is
// checked like one built here, file by file while it is copied into the image.
type families struct {
	folder, key string
	say         func(string, ...any)
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error
}

const (
	hostPending = "HOST-PENDING" // in/: the host is building this family
	waitLimit   = 3600 * time.Second
)

// familyKey names everything that decides a family: the spec, the source inventory and the digests of the rows.
func familyKey(spec, inventory *pyjson.Object, digests map[string]string) string {
	assets := pyjson.New()
	for _, role := range slices.Sorted(mapKeys(digests)) {
		assets.Set(role, digests[role])
	}
	sum := sha256.Sum256(pyjson.Dumps(pyjson.New().Set("schema", 1).Set("spec", spec).Set("inventory", inventory).Set("assets", assets), -1, true))
	return hex.EncodeToString(sum[:])[:24]
}

func (f *families) result(outcome string, details *pyjson.Object) {
	record := pyjson.New().Set("key", f.key).Set("outcome", outcome)
	for _, k := range details.Keys() {
		record.Set(k, details.Get(k))
	}
	// the outcome is for the host; a store that cannot take it does not stop the build
	_ = writeNew(filepath.Join(f.folder, "result.json"), append(pyjson.Dumps(record, 2, true), '\n'), 0o644)
	f.say("shared-cache family store: %s %s %s", outcome, f.key, pyjson.Dumps(details, -1, false))
}

// staged is the folder of the family the host staged for this key, after waiting up to an hour while the host
// builds it; empty when there is none.
func (f *families) staged(ctx context.Context) (string, error) {
	pending := filepath.Join(f.folder, "in", hostPending)
	exists := func() bool { _, err := os.Stat(pending); return err == nil }
	started := f.now()
	for last := started; exists() && f.now().Sub(started) < waitLimit; {
		if err := f.sleep(ctx, 15*time.Second); err != nil {
			return "", err
		}
		if f.now().Sub(last) >= 300*time.Second {
			last = f.now()
			f.say("shared-cache family store: still waiting for the host (%d s)", int(f.now().Sub(started).Seconds()))
		}
	}
	dir := filepath.Join(f.folder, "in", f.key)
	if !regular(filepath.Join(dir, "entry.json")) {
		f.result("miss", pyjson.New().Set("host_wait_seconds", seconds(f.now().Sub(started))))
		return "", nil
	}
	return dir, nil
}

// unpinned checks the files of the staged family in DIR that the release does not pin (the builder's records, the
// guest metadata) against the entry's own record; the pinned ones are checked on their way into the image.
func unpinned(ctx context.Context, dir string, pins map[string]string) error {
	entry, err := readObject(filepath.Join(dir, "entry.json"))
	if err != nil {
		return err
	}
	files := entry.Obj("files")
	if files == nil {
		return errors.New("the staged entry lists no files")
	}
	for _, name := range files.Keys() {
		if _, pinned := pins[name]; pinned {
			continue
		}
		if sum, err := fileSHA256(ctx, filepath.Join(dir, name)); err != nil {
			return err
		} else if sum != files.Obj(name).Str("sha256") {
			return errors.New(name + " is not the file the entry recorded")
		}
	}
	return nil
}

// offer copies the family in DIR into out/KEY/ with its record, for the host to check and keep. SUMS has the sha256
// of the files that were hashed on their way into the image. Failing to offer does not fail the build.
func (f *families) offer(ctx context.Context, rep *work.Report, dir string, sums map[string]string) {
	out := filepath.Join(f.folder, "out")
	partial := filepath.Join(out, ".partial-"+f.key)
	err := func() error {
		if err := errors.Join(os.RemoveAll(partial), os.MkdirAll(partial, 0o755)); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		files := pyjson.New()
		for _, e := range entries {
			if !e.Type().IsRegular() {
				return errors.New("a family holds regular files only: " + e.Name())
			}
			sum, size, err := copyFile(ctx, rep, filepath.Join(dir, e.Name()), filepath.Join(partial, e.Name()))
			if err != nil {
				return err
			}
			if want, ok := sums[e.Name()]; ok && want != sum {
				return errors.New(e.Name() + " changed while it was copied")
			}
			files.Set(e.Name(), pyjson.New().Set("sha256", sum).Set("size", size))
		}
		entry := pyjson.New().Set("schema", 1).Set("key", f.key).Set("files", files).Set("origin", "builder")
		if err := os.WriteFile(filepath.Join(partial, "entry.json"), append(pyjson.Dumps(entry, 2, true), '\n'), 0o644); err != nil {
			return err
		}
		return os.Rename(partial, filepath.Join(out, f.key))
	}()
	if err != nil {
		os.RemoveAll(partial)
		f.result("not stored", pyjson.New().Set("reason", err.Error()))
		return
	}
	f.result("stored", pyjson.New())
}
