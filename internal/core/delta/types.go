// Package delta implements the Stock + 7-Part Delta ledger (delta.json) and the
// "Zero Unexplained Diffs From Stock" checkpoint verifier.
//
// Every build is modeled as immutable Stock macOS 27 plus a verified per-part delta
// across 7 independent parts (system, kernel, cryptex, data, preboot, recovery, efi),
// where every differing file is declared with one of 4 verbs: added, modified, replaced,
// or removed.
package delta

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// SchemaVersion is the current on-disk schema version for delta.json and stock.json.
const SchemaVersion = 1

// Part identifies one of the 7 independent image parts.
type Part string

const (
	PartSystem   Part = "system"
	PartKernel   Part = "kernel"
	PartCryptex  Part = "cryptex"
	PartData     Part = "data"
	PartPreboot  Part = "preboot"
	PartRecovery Part = "recovery"
	PartEFI      Part = "efi"
)

// AllParts lists the 7 independent parts in assembly order.
var AllParts = []Part{
	PartSystem,
	PartKernel,
	PartCryptex,
	PartData,
	PartPreboot,
	PartRecovery,
	PartEFI,
}

// ValidPart reports whether p is one of the 7 defined parts.
func ValidPart(p Part) bool {
	return slices.Contains(AllParts, p)
}

// Verb classifies how a file in a part differs from pristine stock macOS 27.
type Verb string

const (
	VerbAdded    Verb = "added"
	VerbModified Verb = "modified"
	VerbReplaced Verb = "replaced"
	VerbRemoved  Verb = "removed"
)

// Status mirrors patch.json schema 3 maturity status ("tested" | "experimental" | "dev").
type Status string

const (
	StatusTested       Status = "tested"
	StatusExperimental Status = "experimental"
	StatusDev          Status = "dev"
)

// ValidStatus reports whether s is one of the 3 defined patch maturity statuses.
func ValidStatus(s Status) bool {
	return s == StatusTested || s == StatusExperimental || s == StatusDev
}

// EntryKind is "file" (regular file) or "symlink".
type EntryKind string

const (
	KindFile    EntryKind = "file"
	KindSymlink EntryKind = "symlink"
)

// Origin records where an added or replaced file came from.
type Origin struct {
	Kind   string `json:"kind"`             // hao, apple, tahoe, kdk, oclp, opencore, generated
	Name   string `json:"name,omitempty"`   // human-readable origin name
	Row    string `json:"row,omitempty"`    // input manifest row name
	Source string `json:"source,omitempty"` // repo source path (for hao-compiled artifacts)
	Note   string `json:"note,omitempty"`
}

// Entry is one declared difference from pristine stock macOS 27 inside a part.
type Entry struct {
	Path        string    `json:"path"`
	Verb        Verb      `json:"verb"`
	Kind        EntryKind `json:"kind,omitempty"` // default "file"
	Patch       string    `json:"patch"`
	Status      Status    `json:"status,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	StockSHA256 string    `json:"stock_sha256,omitempty"`
	StockTarget string    `json:"stock_target,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	Target      string    `json:"target,omitempty"`
	Size        int64     `json:"size,omitempty"`
	Mode        string    `json:"mode,omitempty"`
	Owner       string    `json:"owner,omitempty"`
	Flags       []string  `json:"flags,omitempty"`
	Origin      *Origin   `json:"origin,omitempty"`
	Ops         []string  `json:"ops,omitempty"`
}

// EffectiveKind returns KindFile if Kind is empty.
func (e Entry) EffectiveKind() EntryKind {
	if e.Kind == "" {
		return KindFile
	}
	return e.Kind
}

// Delta is the complete per-part delta.json ledger.
type Delta struct {
	Schema      int     `json:"schema"`
	Part        Part    `json:"part"`
	OSBuild     string  `json:"os_build,omitempty"`
	DonorBuild  string  `json:"donor_build,omitempty"`
	Target      string  `json:"target,omitempty"`
	StockDigest string  `json:"stock_digest,omitempty"`
	Digest      string  `json:"digest,omitempty"`
	Entries     []Entry `json:"entries"`
}

// Counts summarizes the number of entries per verb.
type Counts struct {
	Added    int `json:"added"`
	Modified int `json:"modified"`
	Replaced int `json:"replaced"`
	Removed  int `json:"removed"`
	Total    int `json:"total"`
}

var reSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Summary returns per-verb counts.
func (d *Delta) Summary() Counts {
	var c Counts
	if d == nil {
		return c
	}
	for _, e := range d.Entries {
		switch e.Verb {
		case VerbAdded:
			c.Added++
		case VerbModified:
			c.Modified++
		case VerbReplaced:
			c.Replaced++
		case VerbRemoved:
			c.Removed++
		}
	}
	c.Total = len(d.Entries)
	return c
}

// Canonicalize sorts entries by Path, sorts Flags within each entry, normalizes Schema,
// and recomputes Digest deterministically.
func (d *Delta) Canonicalize() {
	if d.Schema == 0 {
		d.Schema = SchemaVersion
	}
	if d.Entries == nil {
		d.Entries = []Entry{}
	}
	for i := range d.Entries {
		if d.Entries[i].Kind == "" {
			d.Entries[i].Kind = KindFile
		}
		if len(d.Entries[i].Flags) > 1 {
			slices.Sort(d.Entries[i].Flags)
			d.Entries[i].Flags = slices.Compact(d.Entries[i].Flags)
		}
	}
	slices.SortFunc(d.Entries, func(a, b Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	d.Digest = d.computeDigest()
}

func (d *Delta) computeDigest() string {
	copyDelta := *d
	copyDelta.Digest = ""
	raw, _ := json.Marshal(copyDelta)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

const maxPathLen = 1024

// PlainPath reports whether name is a relative slash-separated path with no empty, ".", or ".."
// segment, no backslash, and no control character.
func PlainPath(name string) bool {
	if name == "" || len(name) > maxPathLen || !utf8.ValidString(name) || strings.ContainsRune(name, '\\') {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Validate checks every structural and semantic invariant on d.
func (d *Delta) Validate() error {
	if d == nil {
		return errors.New("delta is nil")
	}
	var bad []string
	add := func(format string, a ...any) { bad = append(bad, fmt.Sprintf(format, a...)) }
	if d.Schema != SchemaVersion {
		add("schema must be %d, got %d", SchemaVersion, d.Schema)
	}
	if !ValidPart(d.Part) {
		add("unknown part %q", d.Part)
	}
	seen := make(map[string]bool, len(d.Entries))
	for i, e := range d.Entries {
		if !PlainPath(e.Path) {
			add("entry[%d]: invalid relative path %q", i, e.Path)
			continue
		}
		if seen[e.Path] {
			add("%s: duplicate entry", e.Path)
		}
		seen[e.Path] = true
		if e.Patch == "" {
			add("%s: missing patch name", e.Path)
		}
		if e.Status != "" && e.Status != StatusTested && e.Status != StatusExperimental && e.Status != StatusDev {
			add("%s: invalid status %q", e.Path, e.Status)
		}
		kind := e.EffectiveKind()
		if kind != KindFile && kind != KindSymlink {
			add("%s: invalid kind %q", e.Path, e.Kind)
			continue
		}
		switch e.Verb {
		case VerbAdded:
			if e.StockSHA256 != "" || e.StockTarget != "" {
				add("%s: added entry must not declare stock_sha256 or stock_target", e.Path)
			}
			if kind == KindFile && !reSHA256.MatchString(e.SHA256) {
				add("%s: added file must declare valid sha256", e.Path)
			}
			if kind == KindSymlink && e.Target == "" {
				add("%s: added symlink must declare target", e.Path)
			}
		case VerbModified:
			if kind == KindFile {
				if !reSHA256.MatchString(e.StockSHA256) {
					add("%s: modified file must declare valid stock_sha256", e.Path)
				}
				if !reSHA256.MatchString(e.SHA256) {
					add("%s: modified file must declare valid sha256", e.Path)
				}
			} else {
				if e.StockTarget == "" || e.Target == "" {
					add("%s: modified symlink must declare stock_target and target", e.Path)
				}
			}
			if len(e.Ops) == 0 {
				add("%s: modified entry must declare at least one op", e.Path)
			}
		case VerbReplaced:
			if kind == KindFile {
				if !reSHA256.MatchString(e.StockSHA256) {
					add("%s: replaced file must declare valid stock_sha256", e.Path)
				}
				if !reSHA256.MatchString(e.SHA256) {
					add("%s: replaced file must declare valid sha256", e.Path)
				}
			} else {
				if e.StockTarget == "" && !reSHA256.MatchString(e.StockSHA256) {
					add("%s: replaced symlink must declare stock_target or stock_sha256", e.Path)
				}
				if e.Target == "" {
					add("%s: replaced symlink must declare target", e.Path)
				}
			}
		case VerbRemoved:
			if e.SHA256 != "" || e.Target != "" {
				add("%s: removed entry must not declare sha256 or target", e.Path)
			}
			if kind == KindFile && !reSHA256.MatchString(e.StockSHA256) {
				add("%s: removed file must declare valid stock_sha256", e.Path)
			}
			if kind == KindSymlink && e.StockTarget == "" {
				add("%s: removed symlink must declare stock_target", e.Path)
			}
		default:
			add("%s: unknown verb %q", e.Path, e.Verb)
		}
	}
	if d.Digest != "" {
		want := d.computeDigest()
		if d.Digest != want {
			add("digest mismatch: header %s, computed %s", d.Digest, want)
		}
	}
	if len(bad) > 0 {
		return errors.New("invalid delta:\n  " + strings.Join(bad, "\n  "))
	}
	return nil
}

// MarshalJSONIndent encodes d canonically with 2-space indentation and a trailing newline.
func (d *Delta) MarshalJSONIndent() ([]byte, error) {
	d.Canonicalize()
	if err := d.Validate(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteFile atomically writes d to path.
func (d *Delta) WriteFile(path string) error {
	raw, err := d.MarshalJSONIndent()
	if err != nil {
		return err
	}
	return writeAtomic(path, raw)
}

// ReadFile reads and validates a delta.json file.
func ReadFile(path string) (*Delta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var d Delta
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &d, nil
}

func writeAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hao-delta-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
