package artifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/lythka/hao/internal/core/delta"
)

// EntryKind classifies a node inside a Tree.
type EntryKind string

const (
	KindFile    EntryKind = "file"
	KindSymlink EntryKind = "symlink"
	KindDir     EntryKind = "dir"
)

// TreeEntry is one file, symlink, or directory in a canonical Tree with its preserved metadata.
// Timestamps (mtime/atime/birthtime) and ACLs are intentionally excluded from TreeEntry:
// trees are content- and metadata-addressed without timestamp drift or stray ACLs.
type TreeEntry struct {
	Path   string            `json:"path"`
	Kind   EntryKind         `json:"kind"`
	Digest Digest            `json:"digest,omitempty"`
	Target string            `json:"target,omitempty"`
	Size   int64             `json:"size,omitempty"`
	Mode   uint32            `json:"mode,omitempty"`
	UID    uint32            `json:"uid,omitempty"`
	GID    uint32            `json:"gid,omitempty"`
	Flags  []string          `json:"flags,omitempty"`
	Xattrs map[string][]byte `json:"xattrs,omitempty"`
}

// Tree is a canonical, content-addressed directory tree with explicit metadata invariants.
type Tree struct {
	Entries   []TreeEntry `json:"entries"`
	StripACLs bool        `json:"strip_acls"` // invariant: ACLs are stripped on materialization
	FAT32     bool        `json:"fat32,omitempty"`
	Digest    Digest      `json:"digest,omitempty"`
}

// Canonicalize sorts entries by Path, normalizes Flags, strips AppleDouble/ACL noise flags,
// enforces StripACLs = true, and recomputes Digest deterministically.
func (t *Tree) Canonicalize() {
	t.StripACLs = true
	if t.Entries == nil {
		t.Entries = []TreeEntry{}
	}
	for i := range t.Entries {
		if t.Entries[i].Kind == "" {
			t.Entries[i].Kind = KindFile
		}
		if len(t.Entries[i].Flags) > 1 {
			slices.Sort(t.Entries[i].Flags)
			t.Entries[i].Flags = slices.Compact(t.Entries[i].Flags)
		}
		if len(t.Entries[i].Xattrs) == 0 {
			t.Entries[i].Xattrs = nil
		}
	}
	slices.SortFunc(t.Entries, func(a, b TreeEntry) int {
		return strings.Compare(a.Path, b.Path)
	})
	t.Digest = t.computeDigest()
}

func (t *Tree) computeDigest() Digest {
	cp := *t
	cp.Digest = ""
	raw, _ := json.Marshal(cp)
	return DigestBytes(raw)
}

// Validate checks every path, kind, digest, ACL-strip, and (when FAT32 is set) FAT32 hygiene invariant.
func (t *Tree) Validate() error {
	if t == nil {
		return errors.New("tree is nil")
	}
	if !t.StripACLs {
		return errors.New("tree violates ACL-strip invariant (strip_acls must be true)")
	}
	seen := make(map[string]bool, len(t.Entries))
	for i, e := range t.Entries {
		if !delta.PlainPath(e.Path) {
			return fmt.Errorf("entry[%d]: invalid path %q", i, e.Path)
		}
		if seen[e.Path] {
			return fmt.Errorf("duplicate path %q", e.Path)
		}
		seen[e.Path] = true
		switch e.Kind {
		case KindFile:
			if !e.Digest.Valid() {
				return fmt.Errorf("%s: file missing valid sha256 digest", e.Path)
			}
		case KindSymlink:
			if e.Target == "" {
				return fmt.Errorf("%s: symlink missing target", e.Path)
			}
		case KindDir:
		default:
			return fmt.Errorf("%s: unknown entry kind %q", e.Path, e.Kind)
		}
		for xk := range e.Xattrs {
			if xk == "com.apple.acl" || strings.HasPrefix(xk, "com.apple.quarantine") {
				return fmt.Errorf("%s: forbidden xattr %q violates hygiene invariant", e.Path, xk)
			}
		}
	}
	if t.FAT32 {
		if err := t.CheckFAT32Hygiene(); err != nil {
			return err
		}
	}
	if t.Digest != "" {
		if want := t.computeDigest(); t.Digest != want {
			return fmt.Errorf("tree digest mismatch: header %s, computed %s", t.Digest, want)
		}
	}
	return nil
}

// fat32JunkNames are macOS metadata entries forbidden on FAT32/ESP partitions.
var fat32JunkNames = map[string]bool{
	".DS_Store":               true,
	".Spotlight-V100":         true,
	".fseventsd":              true,
	".Trashes":                true,
	".TemporaryItems":         true,
	".DocumentRevisions-V100": true,
	".VolumeIcon.icns":        true,
}

// CheckFAT32Hygiene verifies that no entry violates FAT32 / EFI System Partition rules:
// no AppleDouble (._*) files, no macOS Finder/Spotlight junk, no symlinks, no xattrs,
// no case-colliding paths, and no illegal FAT32 filename characters.
func (t *Tree) CheckFAT32Hygiene() error {
	if t == nil {
		return nil
	}
	seenLower := make(map[string]string, len(t.Entries))
	for _, e := range t.Entries {
		if e.Kind == KindSymlink {
			return fmt.Errorf("fat32: symlink not allowed at %q", e.Path)
		}
		if len(e.Xattrs) > 0 {
			return fmt.Errorf("fat32: xattrs not allowed at %q", e.Path)
		}
		for seg := range strings.SplitSeq(e.Path, "/") {
			if strings.HasPrefix(seg, "._") || fat32JunkNames[seg] {
				return fmt.Errorf("fat32: forbidden metadata entry %q in %q", seg, e.Path)
			}
			if strings.ContainsAny(seg, `<>:"|?*`) {
				return fmt.Errorf("fat32: illegal character in %q", e.Path)
			}
			if strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
				return fmt.Errorf("fat32: trailing space or dot in %q", e.Path)
			}
		}
		low := strings.ToLower(path.Clean(e.Path))
		if prev, ok := seenLower[low]; ok && prev != e.Path {
			return fmt.Errorf("fat32: case-insensitive path collision between %q and %q", prev, e.Path)
		}
		seenLower[low] = e.Path
	}
	return nil
}
