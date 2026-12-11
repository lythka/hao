package artifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao/internal/core/delta"
)

// InventorySchema is the current canonical Inventory schema version.
const InventorySchema = 1

// InventoryEntry describes one measured input file or binary slice without OS build or Mac model names.
type InventoryEntry struct {
	Path         string    `json:"path"`
	Kind         EntryKind `json:"kind"`
	Digest       Digest    `json:"digest,omitempty"`
	Target       string    `json:"target,omitempty"`
	Size         int64     `json:"size,omitempty"`
	Archs        []string  `json:"archs,omitempty"`
	Symbols      []string  `json:"symbols,omitempty"`
	Capabilities []string  `json:"capabilities,omitempty"`
}

// Inventory is a content- and capability-based summary of an input (IPSW, donor, volume, or kit).
// By contract (Standard B1 / F), an Inventory MUST NOT carry macOS build strings (e.g. 26B131)
// or Mac hardware model identifiers (e.g. MacBookPro9,2).
type Inventory struct {
	Schema       int              `json:"schema"`
	Subject      string           `json:"subject"`
	Entries      []InventoryEntry `json:"entries"`
	Capabilities []string         `json:"capabilities,omitempty"`
	Digest       Digest           `json:"digest,omitempty"`
}

// Patterns that catch leaked Apple OS build numbers (e.g. 26B131, 25G342, 99Z999),
// Apple hardware model identifiers (e.g. MacBookPro9,2, iMac14,2, SyntheticMac99,1),
// and Apple board IDs (e.g. Mac-6F01561E16C75D06, Mac-FFFFFFFFFFFFFFFF).
var (
	reOSBuild  = regexp.MustCompile(`\b[0-9]{2}[A-Z][0-9]{2,4}[a-z]?\b`)
	reMacModel = regexp.MustCompile(`\b(?:MacBookPro|MacBookAir|MacBook|iMacPro|iMac|MacMini|MacPro|MacStudio|Mac|SyntheticMac)[0-9]{1,2},[0-9]{1,2}\b`)
	reBoardID  = regexp.MustCompile(`\bMac-[0-9A-Fa-f]{16}\b`)
)

// ContainsIdentityString reports whether s embeds an OS build number, Mac model identifier, or board ID.
func ContainsIdentityString(s string) bool {
	return reOSBuild.MatchString(s) || reMacModel.MatchString(s) || reBoardID.MatchString(s)
}

// Canonicalize sorts entries, architectures, symbols, and capabilities and recomputes Digest.
func (inv *Inventory) Canonicalize() {
	if inv.Schema == 0 {
		inv.Schema = InventorySchema
	}
	if inv.Entries == nil {
		inv.Entries = []InventoryEntry{}
	}
	for i := range inv.Entries {
		if inv.Entries[i].Kind == "" {
			inv.Entries[i].Kind = KindFile
		}
		sortUnique(&inv.Entries[i].Archs)
		sortUnique(&inv.Entries[i].Symbols)
		sortUnique(&inv.Entries[i].Capabilities)
	}
	slices.SortFunc(inv.Entries, func(a, b InventoryEntry) int {
		return strings.Compare(a.Path, b.Path)
	})
	sortUnique(&inv.Capabilities)
	inv.Digest = inv.computeDigest()
}

func sortUnique(s *[]string) {
	if len(*s) <= 1 {
		return
	}
	slices.Sort(*s)
	*s = slices.Compact(*s)
}

func (inv *Inventory) computeDigest() Digest {
	cp := *inv
	cp.Digest = ""
	raw, _ := json.Marshal(cp)
	return DigestBytes(raw)
}

// Validate verifies structural invariants and guarantees no OS build or Mac model strings leaked into inv.
func (inv *Inventory) Validate() error {
	if inv == nil {
		return errors.New("inventory is nil")
	}
	if inv.Schema != InventorySchema {
		return fmt.Errorf("inventory schema must be %d, got %d", InventorySchema, inv.Schema)
	}
	if inv.Subject == "" {
		return errors.New("inventory missing subject")
	}
	if ContainsIdentityString(inv.Subject) {
		return fmt.Errorf("inventory subject %q must not contain OS build or Mac model strings", inv.Subject)
	}
	for _, cap := range inv.Capabilities {
		if ContainsIdentityString(cap) {
			return fmt.Errorf("inventory capability %q must not contain OS build or Mac model strings", cap)
		}
	}
	seen := make(map[string]bool, len(inv.Entries))
	for i, e := range inv.Entries {
		if !delta.PlainPath(e.Path) {
			return fmt.Errorf("entry[%d]: invalid path %q", i, e.Path)
		}
		if seen[e.Path] {
			return fmt.Errorf("duplicate inventory path %q", e.Path)
		}
		seen[e.Path] = true
		if e.Kind == KindFile && !e.Digest.Valid() {
			return fmt.Errorf("%s: file inventory entry missing valid digest", e.Path)
		}
		if e.Kind == KindSymlink && e.Target == "" {
			return fmt.Errorf("%s: symlink inventory entry missing target", e.Path)
		}
		for _, cap := range e.Capabilities {
			if ContainsIdentityString(cap) {
				return fmt.Errorf("%s: capability %q must not contain OS build or Mac model strings", e.Path, cap)
			}
		}
	}
	if inv.Digest != "" {
		if want := inv.computeDigest(); inv.Digest != want {
			return fmt.Errorf("inventory digest mismatch: header %s, computed %s", inv.Digest, want)
		}
	}
	return nil
}
