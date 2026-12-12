package delta

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// FindingKind classifies a checkpoint verification violation.
type FindingKind string

const (
	FindingUnexplainedAdded   FindingKind = "unexplained_added"
	FindingUnexplainedChanged FindingKind = "unexplained_changed"
	FindingUnexplainedRemoved FindingKind = "unexplained_removed"
	FindingWrongVerb          FindingKind = "wrong_verb"
	FindingModeMismatch       FindingKind = "mode_mismatch"
	FindingSHAMismatch        FindingKind = "sha_mismatch"
	FindingStockMismatch      FindingKind = "stock_mismatch"
	FindingMissingAdded       FindingKind = "missing_added"
	FindingStillPresent       FindingKind = "still_present"
	FindingUnchangedOnDisk    FindingKind = "unchanged_on_disk"
)

// Finding describes one concrete discrepancy between stock, actual, and delta.json.
type Finding struct {
	Path   string      `json:"path"`
	Kind   FindingKind `json:"kind"`
	Detail string      `json:"detail"`
}

// CheckpointReport summarizes a completed verification pass.
type CheckpointReport struct {
	Part        Part      `json:"part"`
	StockFiles  int       `json:"stock_files"`
	ActualFiles int       `json:"actual_files"`
	Declared    Counts    `json:"declared"`
	Findings    []Finding `json:"findings,omitempty"`
}

// DriftError is returned by VerifyCheckpoint when the "Zero Unexplained Diffs From Stock"
// invariant is violated.
type DriftError struct {
	Report *CheckpointReport
}

func (e *DriftError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "delta checkpoint failed for part %s: %d unexplained/mismatched diff(s)", e.Report.Part, len(e.Report.Findings))
	limit := min(len(e.Report.Findings), 20)
	for i := range limit {
		f := e.Report.Findings[i]
		fmt.Fprintf(&b, "\n  [%s] %s: %s", f.Kind, f.Path, f.Detail)
	}
	if len(e.Report.Findings) > limit {
		fmt.Fprintf(&b, "\n  ... and %d more", len(e.Report.Findings)-limit)
	}
	return b.String()
}

// VerifyCheckpoint enforces the Hard Invariant ("Zero Unexplained Diffs From Stock"):
// every difference between stock and actual MUST be backed by a matching delta entry,
// and every delta entry MUST match the actual on-disk state.
func VerifyCheckpoint(stock, actual *StockManifest, d *Delta) (*CheckpointReport, error) {
	if stock == nil || actual == nil {
		return nil, fmt.Errorf("stock and actual manifests are required")
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	if stock.Part != d.Part || actual.Part != d.Part {
		return nil, fmt.Errorf("part mismatch: stock=%s actual=%s delta=%s", stock.Part, actual.Part, d.Part)
	}

	rep := &CheckpointReport{
		Part:        d.Part,
		StockFiles:  len(stock.Entries),
		ActualFiles: len(actual.Entries),
		Declared:    d.Summary(),
	}

	declared := make(map[string]Entry, len(d.Entries))
	for _, e := range d.Entries {
		declared[e.Path] = e
	}
	checked := make(map[string]bool, len(d.Entries))

	// 1. Walk every path in actual and compare against stock.
	for _, act := range actual.Entries {
		st, inStock := stock.Lookup(act.Path)
		if act.Kind == KindFile {
			want := st.Mode
			if e, ok := declared[act.Path]; ok && e.Mode != "" {
				want = e.Mode
			}
			if !matchesMode(want, act.Mode) {
				rep.Findings = append(rep.Findings, Finding{
					Path: act.Path, Kind: FindingModeMismatch,
					Detail: fmt.Sprintf("expected mode %s, disk has %s", want, act.Mode),
				})
				checked[act.Path] = true
				continue
			}
		}
		if !inStock {
			// File was added relative to stock.
			e, ok := declared[act.Path]
			if !ok {
				rep.Findings = append(rep.Findings, Finding{
					Path:   act.Path,
					Kind:   FindingUnexplainedAdded,
					Detail: fmt.Sprintf("new %s not declared in delta.json", act.Kind),
				})
				continue
			}
			checked[act.Path] = true
			if e.Verb != VerbAdded {
				rep.Findings = append(rep.Findings, Finding{
					Path:   act.Path,
					Kind:   FindingWrongVerb,
					Detail: fmt.Sprintf("absent in stock but delta declares %q instead of added", e.Verb),
				})
				continue
			}
			if !matchesActual(e, act) {
				rep.Findings = append(rep.Findings, Finding{
					Path:   act.Path,
					Kind:   FindingSHAMismatch,
					Detail: actualMismatchDetail(e, act),
				})
			}
			continue
		}

		// Present in both stock and actual.
		if stockEqual(st, act) && matchesMode(st.Mode, act.Mode) {
			if e, ok := declared[act.Path]; ok {
				checked[act.Path] = true
				kind := FindingUnchangedOnDisk
				if e.Verb == VerbRemoved {
					kind = FindingStillPresent
				}
				rep.Findings = append(rep.Findings, Finding{
					Path:   act.Path,
					Kind:   kind,
					Detail: fmt.Sprintf("delta declares %q, but file on disk is still identical to stock", e.Verb),
				})
			}
			continue
		}

		// Differs from stock.
		e, ok := declared[act.Path]
		if !ok {
			rep.Findings = append(rep.Findings, Finding{
				Path:   act.Path,
				Kind:   FindingUnexplainedChanged,
				Detail: fmt.Sprintf("differs from stock (%s -> %s) with no delta.json entry", shortDigest(st), shortDigest(act)),
			})
			continue
		}
		checked[act.Path] = true
		if e.Verb != VerbModified && e.Verb != VerbReplaced {
			rep.Findings = append(rep.Findings, Finding{
				Path:   act.Path,
				Kind:   FindingWrongVerb,
				Detail: fmt.Sprintf("changed from stock, but delta declares %q instead of modified/replaced", e.Verb),
			})
			continue
		}
		if !matchesStock(e, st) {
			rep.Findings = append(rep.Findings, Finding{
				Path:   act.Path,
				Kind:   FindingStockMismatch,
				Detail: stockMismatchDetail(e, st),
			})
		}
		if !matchesActual(e, act) {
			rep.Findings = append(rep.Findings, Finding{
				Path:   act.Path,
				Kind:   FindingSHAMismatch,
				Detail: actualMismatchDetail(e, act),
			})
		}
	}

	// 2. Walk every path in stock missing from actual (removals).
	for _, st := range stock.Entries {
		if _, exists := actual.Lookup(st.Path); exists {
			continue
		}
		e, ok := declared[st.Path]
		if !ok {
			rep.Findings = append(rep.Findings, Finding{
				Path:   st.Path,
				Kind:   FindingUnexplainedRemoved,
				Detail: fmt.Sprintf("present in stock (%s) but missing on disk with no delta.json removal", shortDigest(st)),
			})
			continue
		}
		checked[st.Path] = true
		if e.Verb != VerbRemoved {
			rep.Findings = append(rep.Findings, Finding{
				Path:   st.Path,
				Kind:   FindingWrongVerb,
				Detail: fmt.Sprintf("removed from disk, but delta declares %q instead of removed", e.Verb),
			})
			continue
		}
		if !matchesStock(e, st) {
			rep.Findings = append(rep.Findings, Finding{
				Path:   st.Path,
				Kind:   FindingStockMismatch,
				Detail: stockMismatchDetail(e, st),
			})
		}
	}

	// 3. Any remaining declared entries were neither in stock nor in actual (phantom entries).
	for _, e := range d.Entries {
		if checked[e.Path] {
			continue
		}
		rep.Findings = append(rep.Findings, Finding{
			Path:   e.Path,
			Kind:   FindingMissingAdded,
			Detail: fmt.Sprintf("delta declares %q, but path is absent from both stock and disk", e.Verb),
		})
	}

	slices.SortFunc(rep.Findings, func(a, b Finding) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})

	if len(rep.Findings) > 0 {
		return rep, &DriftError{Report: rep}
	}
	return rep, nil
}

// VerifyRoot snapshots actualRoot and verifies it against stock and d.
func VerifyRoot(ctx context.Context, stock *StockManifest, actualRoot string, ignore []string, d *Delta) (*CheckpointReport, error) {
	if stock == nil {
		return nil, fmt.Errorf("stock manifest is nil")
	}
	actual, err := SnapshotRoot(ctx, stock.Part, stock.OSBuild, actualRoot, ignore)
	if err != nil {
		return nil, err
	}
	return VerifyCheckpoint(stock, actual, d)
}

// Older manifests can omit a mode. Schema 3 accepts both 755 and 0755.
func matchesMode(want, got string) bool {
	return want == "" || (got != "" && strings.TrimLeft(want, "0") == strings.TrimLeft(got, "0"))
}

func stockEqual(a, b StockEntry) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Kind == KindSymlink {
		return a.Target == b.Target
	}
	return a.SHA256 == b.SHA256
}

func matchesActual(e Entry, act StockEntry) bool {
	if e.EffectiveKind() != act.Kind {
		return false
	}
	if act.Kind == KindSymlink {
		return e.Target == act.Target
	}
	return e.SHA256 == act.SHA256
}

func matchesStock(e Entry, st StockEntry) bool {
	if st.Kind == KindSymlink {
		return e.StockTarget == st.Target
	}
	return e.StockSHA256 == st.SHA256
}

func shortDigest(s StockEntry) string {
	if s.Kind == KindSymlink {
		return "symlink->" + s.Target
	}
	if len(s.SHA256) >= 12 {
		return s.SHA256[:12]
	}
	return s.SHA256
}

func actualMismatchDetail(e Entry, act StockEntry) string {
	if e.EffectiveKind() != act.Kind {
		return fmt.Sprintf("delta declares kind %s, disk has %s", e.EffectiveKind(), act.Kind)
	}
	if act.Kind == KindSymlink {
		return fmt.Sprintf("delta declares target %q, disk has %q", e.Target, act.Target)
	}
	return fmt.Sprintf("delta declares sha256 %s, disk has %s", e.SHA256, act.SHA256)
}

func stockMismatchDetail(e Entry, st StockEntry) string {
	if st.Kind == KindSymlink {
		return fmt.Sprintf("delta declares stock_target %q, stock manifest has %q", e.StockTarget, st.Target)
	}
	return fmt.Sprintf("delta declares stock_sha256 %s, stock manifest has %s", e.StockSHA256, st.SHA256)
}
