package delta

import (
	"fmt"
	"path/filepath"
	"slices"
	"sync"
)

// Ledger records per-part file deltas during an image assembly.
// It is safe for concurrent use by parallel build steps and composes sequential
// operations on the same path cleanly (preserving original stock hashes and
// cancelling added-then-removed paths).
type Ledger struct {
	mu         sync.Mutex
	osBuild    string
	donorBuild string
	target     string
	stocks     map[Part]*StockManifest
	entries    map[Part]map[string]Entry
}

// NewLedger creates an empty 7-part delta ledger.
func NewLedger(osBuild, donorBuild, target string) *Ledger {
	return &Ledger{
		osBuild:    osBuild,
		donorBuild: donorBuild,
		target:     target,
		stocks:     map[Part]*StockManifest{},
		entries:    map[Part]map[string]Entry{},
	}
}

// AttachStock binds a pristine StockManifest to part so RecordInstall can automatically
// classify each write as added, replaced, or modified against stock.
func (l *Ledger) AttachStock(m *StockManifest) {
	if m == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stocks[m.Part] = m
}

// Record merges e into part's delta ledger, composing with any prior entry for e.Path:
//   - added -> modified/replaced stays added with the latest bytes and accumulated ops
//   - replaced/modified -> modified keeps the original stock_sha256 and accumulates ops
//   - added -> removed cancels out (net zero diff from stock)
//   - removed -> added becomes replaced (or cancels if bytes match original stock_sha256!)
func (l *Ledger) Record(part Part, e Entry) error {
	if !ValidPart(part) {
		return fmt.Errorf("unknown part %q", part)
	}
	if e.Kind == "" {
		e.Kind = KindFile
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	partMap := l.entries[part]
	if partMap == nil {
		partMap = map[string]Entry{}
		l.entries[part] = partMap
	}
	prev, had := partMap[e.Path]
	if !had {
		partMap[e.Path] = e
		return nil
	}

	// A return to stock bytes can still leave a declared permission change.
	stock, _ := l.stocks[part].Lookup(e.Path)
	modeUnchanged := e.Mode == "" || matchesMode(stock.Mode, e.Mode)
	switch {
	case prev.Verb == VerbAdded && (e.Verb == VerbAdded || e.Verb == VerbModified || e.Verb == VerbReplaced):
		merged := e
		merged.Verb = VerbAdded
		merged.StockSHA256 = ""
		merged.StockTarget = ""
		if merged.Origin == nil {
			merged.Origin = prev.Origin
		}
		merged.Ops = mergeOps(prev.Ops, e.Ops)
		partMap[e.Path] = merged
	case prev.Verb == VerbAdded && e.Verb == VerbRemoved:
		delete(partMap, e.Path)
	case (prev.Verb == VerbModified || prev.Verb == VerbReplaced) && e.Verb == VerbModified:
		merged := e
		merged.StockSHA256 = prev.StockSHA256
		merged.StockTarget = prev.StockTarget
		if prev.Verb == VerbReplaced && merged.Origin == nil {
			merged.Origin = prev.Origin
		}
		merged.Ops = mergeOps(prev.Ops, e.Ops)
		if modeUnchanged && merged.EffectiveKind() == KindFile && merged.SHA256 == merged.StockSHA256 && merged.StockSHA256 != "" {
			delete(partMap, e.Path)
			return nil
		}
		partMap[e.Path] = merged
	case (prev.Verb == VerbModified || prev.Verb == VerbReplaced) && e.Verb == VerbReplaced:
		merged := e
		merged.StockSHA256 = prev.StockSHA256
		merged.StockTarget = prev.StockTarget
		if modeUnchanged && merged.EffectiveKind() == KindFile && merged.SHA256 == merged.StockSHA256 && merged.StockSHA256 != "" {
			delete(partMap, e.Path)
			return nil
		}
		partMap[e.Path] = merged
	case (prev.Verb == VerbModified || prev.Verb == VerbReplaced) && e.Verb == VerbRemoved:
		merged := e
		merged.StockSHA256 = prev.StockSHA256
		merged.StockTarget = prev.StockTarget
		merged.SHA256 = ""
		merged.Target = ""
		partMap[e.Path] = merged
	case prev.Verb == VerbRemoved && e.Verb == VerbAdded:
		if e.EffectiveKind() == prev.EffectiveKind() &&
			((modeUnchanged && e.EffectiveKind() == KindFile && e.SHA256 == prev.StockSHA256) ||
				(e.EffectiveKind() == KindSymlink && e.Target == prev.StockTarget)) {
			delete(partMap, e.Path)
			return nil
		}
		merged := e
		merged.Verb = VerbReplaced
		merged.StockSHA256 = prev.StockSHA256
		merged.StockTarget = prev.StockTarget
		partMap[e.Path] = merged
	default:
		partMap[e.Path] = e
	}
	return nil
}

// RecordInstall records an installed/edited file or symlink against the attached stock manifest
// for part, automatically choosing added, modified (if ops non-empty), or replaced. If the new
// file matches stock content and permissions, no delta entry is needed (and any prior entry is cleared).
func (l *Ledger) RecordInstall(part Part, e Entry) error {
	if !ValidPart(part) {
		return fmt.Errorf("unknown part %q", part)
	}
	if e.Kind == "" {
		e.Kind = KindFile
	}
	l.mu.Lock()
	stock := l.stocks[part]
	l.mu.Unlock()

	if stock != nil {
		if st, inStock := stock.Lookup(e.Path); inStock {
			if st.Kind == e.Kind &&
				((e.Kind == KindFile && st.SHA256 == e.SHA256 && (e.Mode == "" || matchesMode(st.Mode, e.Mode))) ||
					(e.Kind == KindSymlink && st.Target == e.Target)) {
				l.mu.Lock()
				if pm := l.entries[part]; pm != nil {
					delete(pm, e.Path)
				}
				l.mu.Unlock()
				return nil
			}
			e.StockSHA256 = st.SHA256
			e.StockTarget = st.Target
			if len(e.Ops) > 0 {
				e.Verb = VerbModified
			} else {
				e.Verb = VerbReplaced
			}
		} else {
			e.Verb = VerbAdded
			e.StockSHA256 = ""
			e.StockTarget = ""
		}
	} else if e.Verb == "" {
		if len(e.Ops) > 0 && (e.StockSHA256 != "" || e.StockTarget != "") {
			e.Verb = VerbModified
		} else if e.StockSHA256 != "" || e.StockTarget != "" {
			e.Verb = VerbReplaced
		} else {
			e.Verb = VerbAdded
		}
	}
	return l.Record(part, e)
}

// RecordRemove records the retirement/removal of relPath from part. If a StockManifest is
// attached and relPath was present in stock, its stock hash/target is filled automatically.
func (l *Ledger) RecordRemove(part Part, relPath, patchName, reason string, status Status) error {
	l.mu.Lock()
	stock := l.stocks[part]
	l.mu.Unlock()

	e := Entry{
		Path:   relPath,
		Verb:   VerbRemoved,
		Kind:   KindFile,
		Patch:  patchName,
		Status: status,
		Reason: reason,
	}
	if stock != nil {
		st, ok := stock.Lookup(relPath)
		if !ok {
			// Path did not exist in stock: removing a transient/added file leaves net zero diff from stock.
			l.mu.Lock()
			if pm := l.entries[part]; pm != nil {
				delete(pm, relPath)
			}
			l.mu.Unlock()
			return nil
		}
		e.Kind = st.Kind
		e.StockSHA256 = st.SHA256
		e.StockTarget = st.Target
	}
	return l.Record(part, e)
}

// Build materializes a canonical, validated *Delta for part.
func (l *Ledger) Build(part Part) (*Delta, error) {
	if !ValidPart(part) {
		return nil, fmt.Errorf("unknown part %q", part)
	}
	l.mu.Lock()
	stock := l.stocks[part]
	partMap := l.entries[part]
	entries := make([]Entry, 0, len(partMap))
	for _, e := range partMap {
		entries = append(entries, e)
	}
	osBuild, donorBuild, target := l.osBuild, l.donorBuild, l.target
	l.mu.Unlock()

	d := &Delta{
		Schema:     SchemaVersion,
		Part:       part,
		OSBuild:    osBuild,
		DonorBuild: donorBuild,
		Target:     target,
		Entries:    entries,
	}
	if stock != nil {
		d.StockDigest = stock.Digest
	}
	d.Canonicalize()
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return d, nil
}

// Parts returns the sorted list of parts that have either an attached stock manifest or recorded entries.
func (l *Ledger) Parts() []Part {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Part
	for _, p := range AllParts {
		if l.stocks[p] != nil || len(l.entries[p]) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// WriteAll writes <dir>/<part>.delta.json for every active part in the ledger.
func (l *Ledger) WriteAll(dir string) ([]string, error) {
	parts := l.Parts()
	written := make([]string, 0, len(parts))
	for _, p := range parts {
		d, err := l.Build(p)
		if err != nil {
			return written, fmt.Errorf("build delta for %s: %w", p, err)
		}
		out := filepath.Join(dir, string(p)+".delta.json")
		if err := d.WriteFile(out); err != nil {
			return written, err
		}
		written = append(written, out)
	}
	return written, nil
}

func mergeOps(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	for _, op := range b {
		if !slices.Contains(out, op) {
			out = append(out, op)
		}
	}
	return out
}
