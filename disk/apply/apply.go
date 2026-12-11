// Package apply is the disk engine's exclusive owner of delta application,
// target filesystem mutation, and independent post-apply verification against
// pristine stock snapshots.
//
// Producers never mutate target roots; they return pure core/delta.Delta values
// pointing to staged content in their private staging directory, and disk/apply
// verifies and commits those deltas atomically.
package apply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/lythka/hao/core/delta"
)

// ApplyDelta validates d and applies every entry atomically into targetRoot,
// reading staged file payloads from stageDir (matching entry.Path).
// Every regular file's SHA-256 and Size are verified against the delta before
// writing to targetRoot.
func ApplyDelta(ctx context.Context, targetRoot string, d *delta.Delta, stageDir string) error {
	if d == nil {
		return nil
	}
	if err := d.Validate(); err != nil {
		return fmt.Errorf("apply delta: %w", err)
	}
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return fmt.Errorf("apply delta: mkdir target %s: %w", targetRoot, err)
	}
	root, err := os.OpenRoot(targetRoot)
	if err != nil {
		return fmt.Errorf("apply delta: open target root %s: %w", targetRoot, err)
	}
	defer root.Close()

	// Sort entries deterministically: writes before removals.
	entries := append([]delta.Entry(nil), d.Entries...)
	sort.SliceStable(entries, func(i, j int) bool {
		ri, rj := applyOrder(entries[i]), applyOrder(entries[j])
		if ri != rj {
			return ri < rj
		}
		return entries[i].Path < entries[j].Path
	})

	for _, e := range entries {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if !delta.PlainPath(e.Path) {
			return fmt.Errorf("apply delta: unsafe path %q", e.Path)
		}
		if d.Part == delta.PartEFI && strings.HasPrefix(path.Base(e.Path), "._") {
			return fmt.Errorf("apply delta: FAT32 hygiene forbids AppleDouble %q on EFI", e.Path)
		}
		switch e.Verb {
		case delta.VerbRemoved:
			if err := removePath(root, e.Path); err != nil {
				return fmt.Errorf("apply delta remove %s: %w", e.Path, err)
			}
		case delta.VerbAdded, delta.VerbReplaced, delta.VerbModified:
			if err := writeEntry(root, stageDir, e); err != nil {
				return fmt.Errorf("apply delta %s %s: %w", e.Verb, e.Path, err)
			}
		default:
			return fmt.Errorf("apply delta: unsupported verb %q for %s", e.Verb, e.Path)
		}
	}
	return nil
}

func applyOrder(e delta.Entry) int {
	if e.Verb == delta.VerbRemoved {
		return 2
	}
	return 1
}

func removePath(root *os.Root, rel string) error {
	err := root.Remove(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func parseMode(s string, fallback fs.FileMode) (fs.FileMode, error) {
	if s == "" {
		return fallback, nil
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid mode %q: %w", s, err)
	}
	return fs.FileMode(v), nil
}

func ensureParentDirs(root *os.Root, rel string) error {
	dir := path.Dir(rel)
	if dir == "." || dir == "" {
		return nil
	}
	parts := strings.Split(dir, "/")
	cur := ""
	for _, p := range parts {
		if cur == "" {
			cur = p
		} else {
			cur = cur + "/" + p
		}
		if _, err := root.Lstat(cur); errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(cur, 0o755); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

func writeEntry(root *os.Root, stageDir string, e delta.Entry) error {
	if err := ensureParentDirs(root, e.Path); err != nil {
		return err
	}
	switch e.EffectiveKind() {
	case delta.KindSymlink:
		_ = root.Remove(e.Path)
		return root.Symlink(e.Target, e.Path)

	case delta.KindFile:
		if stageDir == "" {
			return fmt.Errorf("stageDir required to apply regular file %s", e.Path)
		}
		srcPath := filepath.Join(stageDir, filepath.FromSlash(e.Path))
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("read staged %s: %w", e.Path, err)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		if e.SHA256 != "" && gotSHA != e.SHA256 {
			return fmt.Errorf("staged %s sha256 %s != declared %s", e.Path, gotSHA, e.SHA256)
		}
		if e.Size > 0 && int64(len(data)) != e.Size {
			return fmt.Errorf("staged %s size %d != declared %d", e.Path, len(data), e.Size)
		}
		mode, err := parseMode(e.Mode, 0o644)
		if err != nil {
			return err
		}
		tmp := path.Join(path.Dir(e.Path), "."+path.Base(e.Path)+".hao-apply-tmp")
		_ = root.Remove(tmp)
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = root.Remove(tmp)
			return err
		}
		if err := f.Close(); err != nil {
			_ = root.Remove(tmp)
			return err
		}
		if err := root.Chmod(tmp, mode); err != nil {
			_ = root.Remove(tmp)
			return err
		}
		return root.Rename(tmp, e.Path)

	default:
		return fmt.Errorf("unsupported entry kind %q", e.EffectiveKind())
	}
}

// CapturePristine independently snapshots rootDir before any delta is applied.
func CapturePristine(ctx context.Context, part delta.Part, label, rootDir string) (*delta.StockManifest, error) {
	return delta.SnapshotRoot(ctx, part, label, rootDir, nil)
}

// VerifyAgainstPristine independently compares rootDir against the baseline
// pristine snapshot and ledger, verifying both file bytes AND filesystem
// metadata (mode, kind, symlink target). Returns an error if any unexplained
// content or metadata change exists on either declared or untouched stock paths.
func VerifyAgainstPristine(ctx context.Context, baseline *delta.StockManifest, rootDir string, led *delta.Ledger) (*delta.CheckpointReport, error) {
	if baseline == nil || led == nil {
		return nil, fmt.Errorf("verify: baseline and ledger are required")
	}
	led.AttachStock(baseline)
	actual, err := delta.SnapshotRoot(ctx, baseline.Part, baseline.OSBuild, rootDir, nil)
	if err != nil {
		return nil, fmt.Errorf("verify post-snapshot %s: %w", baseline.Part, err)
	}
	d, err := led.Build(baseline.Part)
	if err != nil {
		return nil, err
	}
	cp, err := delta.VerifyCheckpoint(baseline, actual, d)
	if err != nil {
		return cp, err
	}
	declared := map[string]delta.Entry{}
	for _, rec := range d.Entries {
		declared[rec.Path] = rec
		if rec.Verb == delta.VerbRemoved {
			if _, exists := actual.Lookup(rec.Path); exists {
				return cp, fmt.Errorf("verify %s: removed path %s still exists", baseline.Part, rec.Path)
			}
			continue
		}
		got, ok := actual.Lookup(rec.Path)
		if !ok {
			return cp, fmt.Errorf("verify %s: recorded path %s missing on disk", baseline.Part, rec.Path)
		}
		if rec.EffectiveKind() != got.Kind {
			return cp, fmt.Errorf("verify %s: %s kind %s != expected %s", baseline.Part, rec.Path, got.Kind, rec.EffectiveKind())
		}
		if rec.Mode != "" && got.Mode != rec.Mode {
			return cp, fmt.Errorf("verify %s: %s mode %s != expected %s", baseline.Part, rec.Path, got.Mode, rec.Mode)
		}
		if rec.EffectiveKind() == delta.KindSymlink && got.Target != rec.Target {
			return cp, fmt.Errorf("verify %s: %s symlink target %q != expected %q", baseline.Part, rec.Path, got.Target, rec.Target)
		}
		if rec.EffectiveKind() == delta.KindFile && rec.SHA256 != "" && got.SHA256 != rec.SHA256 {
			return cp, fmt.Errorf("verify %s: %s sha256 %s != expected %s", baseline.Part, rec.Path, got.SHA256, rec.SHA256)
		}
	}
	// Also verify untouched stock paths had zero metadata drift (mode or kind).
	for _, st := range baseline.Entries {
		if _, touched := declared[st.Path]; touched {
			continue
		}
		got, ok := actual.Lookup(st.Path)
		if !ok {
			return cp, fmt.Errorf("verify %s: untouched stock path %s disappeared", baseline.Part, st.Path)
		}
		if got.Mode != st.Mode || got.Kind != st.Kind {
			return cp, fmt.Errorf("verify %s: untouched stock path %s metadata drifted (mode %s->%s, kind %s->%s)",
				baseline.Part, st.Path, st.Mode, got.Mode, st.Kind, got.Kind)
		}
	}
	return cp, nil
}
