package delta

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDeltaValidation(t *testing.T) {
	valid := &Delta{
		Schema: SchemaVersion,
		Part:   PartSystem,
		Entries: []Entry{
			{Path: "usr/lib/libhd4000-planes.dylib", Verb: VerbAdded, Patch: "hd4000-planes", SHA256: sha("new"), Status: StatusTested},
			{Path: "System/Library/Extensions/Driver", Verb: VerbModified, Patch: "hd4000-planes", StockSHA256: sha("old"), SHA256: sha("patched"), Ops: []string{"load-hd4000-planes"}},
			{Path: "usr/lib/dyld", Verb: VerbReplaced, Patch: "hao-runtime", StockSHA256: sha("stock-dyld"), SHA256: sha("hao-dyld"), Origin: &Origin{Kind: "hao"}},
			{Path: "System/Library/OldProvider.dylib", Verb: VerbRemoved, Patch: "shared-cache", StockSHA256: sha("folded")},
		},
	}
	valid.Canonicalize()
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid delta, got: %v", err)
	}
	got := valid.Summary()
	if got != (Counts{Added: 1, Modified: 1, Replaced: 1, Removed: 1, Total: 4}) {
		t.Fatalf("unexpected summary: %+v", got)
	}

	cases := []struct {
		name  string
		delta *Delta
	}{
		{"bad part", &Delta{Schema: 1, Part: "bogus"}},
		{"traversal path", &Delta{Schema: 1, Part: PartSystem, Entries: []Entry{{Path: "../etc/passwd", Verb: VerbAdded, Patch: "p", SHA256: sha("x")}}}},
		{"added with stock sha", &Delta{Schema: 1, Part: PartSystem, Entries: []Entry{{Path: "a", Verb: VerbAdded, Patch: "p", StockSHA256: sha("old"), SHA256: sha("new")}}}},
		{"modified without ops", &Delta{Schema: 1, Part: PartSystem, Entries: []Entry{{Path: "a", Verb: VerbModified, Patch: "p", StockSHA256: sha("old"), SHA256: sha("new")}}}},
		{"removed with new sha", &Delta{Schema: 1, Part: PartSystem, Entries: []Entry{{Path: "a", Verb: VerbRemoved, Patch: "p", StockSHA256: sha("old"), SHA256: sha("new")}}}},
		{"duplicate path", &Delta{Schema: 1, Part: PartSystem, Entries: []Entry{
			{Path: "a", Verb: VerbAdded, Patch: "p1", SHA256: sha("1")},
			{Path: "a", Verb: VerbAdded, Patch: "p2", SHA256: sha("2")},
		}}},
		{"bad digest", &Delta{Schema: 1, Part: PartSystem, Digest: sha("wrong")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.delta.Validate(); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLedgerCompositionAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	stockDir := t.TempDir()
	writeFile(t, stockDir, "System/Library/Keep.dylib", "keep")
	writeFile(t, stockDir, "System/Library/Edit.dylib", "stock-edit")
	writeFile(t, stockDir, "System/Library/Replace.dylib", "stock-replace")
	writeFile(t, stockDir, "System/Library/Retire.dylib", "stock-retire")

	stock, err := SnapshotRoot(ctx, PartSystem, "26B131", stockDir, DefaultIgnorePrefixes)
	if err != nil {
		t.Fatal(err)
	}

	led := NewLedger("26B131", "25G342", "MacBookPro9,2")
	led.AttachStock(stock)

	// 1. Add a new file, then modify it -> stays VerbAdded with accumulated ops.
	if err := led.RecordInstall(PartSystem, Entry{
		Path: "usr/lib/libnew.dylib", Patch: "p1", SHA256: sha("v1"), Origin: &Origin{Kind: "hao"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.RecordInstall(PartSystem, Entry{
		Path: "usr/lib/libnew.dylib", Patch: "p2", SHA256: sha("v2"), Ops: []string{"tweak"},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Add a temporary file, then remove it -> cancels out completely.
	if err := led.RecordInstall(PartSystem, Entry{Path: "tmp/scratch", Patch: "p1", SHA256: sha("tmp")}); err != nil {
		t.Fatal(err)
	}
	if err := led.RecordRemove(PartSystem, "tmp/scratch", "p2", "cleanup", StatusTested); err != nil {
		t.Fatal(err)
	}

	// 3. Modify stock file twice -> preserves stock_sha256 and merges ops.
	if err := led.RecordInstall(PartSystem, Entry{
		Path: "System/Library/Edit.dylib", Patch: "p1", SHA256: sha("mid"), Ops: []string{"op1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.RecordInstall(PartSystem, Entry{
		Path: "System/Library/Edit.dylib", Patch: "p2", SHA256: sha("final"), Ops: []string{"op2"},
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Replace stock file wholesale.
	if err := led.RecordInstall(PartSystem, Entry{
		Path: "System/Library/Replace.dylib", Patch: "p3", SHA256: sha("tahoe-donor"), Origin: &Origin{Kind: "tahoe"},
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Retire a stock file.
	if err := led.RecordRemove(PartSystem, "System/Library/Retire.dylib", "shared-cache", "folded into cache", StatusTested); err != nil {
		t.Fatal(err)
	}

	// 6. Write identical stock bytes to Keep.dylib -> produces no delta entry.
	if err := led.RecordInstall(PartSystem, Entry{
		Path: "System/Library/Keep.dylib", Patch: "noop", SHA256: sha("keep"),
	}); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	written, err := led.WriteAll(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 1 {
		t.Fatalf("expected 1 delta file, got %v", written)
	}

	d, err := ReadFile(written[0])
	if err != nil {
		t.Fatal(err)
	}
	if d.Summary() != (Counts{Added: 1, Modified: 1, Replaced: 1, Removed: 1, Total: 4}) {
		t.Fatalf("unexpected counts: %+v", d.Summary())
	}
	byPath := map[string]Entry{}
	for _, e := range d.Entries {
		byPath[e.Path] = e
	}
	if e := byPath["System/Library/Edit.dylib"]; e.StockSHA256 != sha("stock-edit") || e.SHA256 != sha("final") || len(e.Ops) != 2 {
		t.Fatalf("unexpected composed edit entry: %+v", e)
	}
	if _, exists := byPath["tmp/scratch"]; exists {
		t.Fatalf("added+removed temp file should have cancelled out")
	}
}

func TestZeroUnexplainedDiffsInvariant(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	// Create pristine stock tree (including a symlink and an ignored .fseventsd file).
	writeFile(t, root, "System/Keep.txt", "keep")
	writeFile(t, root, "System/Edit.bin", "orig-edit")
	writeFile(t, root, "System/Replace.bin", "orig-replace")
	writeFile(t, root, "System/Folded.dylib", "orig-folded")
	writeFile(t, root, ".fseventsd/event", "ignored-meta")
	if err := os.Symlink("Keep.txt", filepath.Join(root, "System", "Link")); err != nil {
		t.Fatal(err)
	}

	stock, err := SnapshotRoot(ctx, PartSystem, "26B131", root, DefaultIgnorePrefixes)
	if err != nil {
		t.Fatal(err)
	}
	// Stock manifest round-trip check.
	stockFile := filepath.Join(t.TempDir(), "stock.json")
	if err := stock.WriteStockFile(stockFile); err != nil {
		t.Fatal(err)
	}
	stock, err = ReadStockFile(stockFile)
	if err != nil {
		t.Fatal(err)
	}

	// Mutate root according to a declared delta.
	writeFile(t, root, "usr/lib/libhao.dylib", "hao-runtime")
	writeFile(t, root, "System/Edit.bin", "patched-edit")
	writeFile(t, root, "System/Replace.bin", "donor-replace")
	if err := os.Remove(filepath.Join(root, "System/Folded.dylib")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "System/Link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("Edit.bin", filepath.Join(root, "System", "Link")); err != nil {
		t.Fatal(err)
	}

	led := NewLedger("26B131", "25G342", "MacBookPro9,2")
	led.AttachStock(stock)
	_ = led.RecordInstall(PartSystem, Entry{Path: "usr/lib/libhao.dylib", Patch: "hao-runtime", SHA256: sha("hao-runtime")})
	_ = led.RecordInstall(PartSystem, Entry{Path: "System/Edit.bin", Patch: "p-edit", SHA256: sha("patched-edit"), Ops: []string{"op-1"}})
	_ = led.RecordInstall(PartSystem, Entry{Path: "System/Replace.bin", Patch: "p-rep", SHA256: sha("donor-replace"), Origin: &Origin{Kind: "tahoe"}})
	_ = led.RecordRemove(PartSystem, "System/Folded.dylib", "shared-cache", "folded", StatusTested)
	_ = led.RecordInstall(PartSystem, Entry{Path: "System/Link", Kind: KindSymlink, Patch: "p-link", Target: "Edit.bin", Origin: &Origin{Kind: "hao"}})

	d, err := led.Build(PartSystem)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Exact match MUST pass with zero findings.
	rep, err := VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, d)
	if err != nil {
		t.Fatalf("expected clean checkpoint pass, got: %v", err)
	}
	if len(rep.Findings) != 0 {
		t.Fatalf("expected 0 findings, got %+v", rep.Findings)
	}

	// 2. Drop an undeclared file -> MUST fail with unexplained_added.
	writeFile(t, root, "usr/local/stray.txt", "oops")
	_, err = VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, d)
	var drift *DriftError
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != FindingUnexplainedAdded {
		t.Fatalf("expected FindingUnexplainedAdded, got %v", err)
	}
	_ = os.Remove(filepath.Join(root, "usr/local/stray.txt"))

	// 3. Tamper 1 byte of an untouched stock file -> MUST fail with unexplained_changed.
	writeFile(t, root, "System/Keep.txt", "keep!")
	_, err = VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, d)
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != FindingUnexplainedChanged {
		t.Fatalf("expected FindingUnexplainedChanged, got %v", err)
	}
	writeFile(t, root, "System/Keep.txt", "keep")

	// 4. Delete an untouched stock file -> MUST fail with unexplained_removed.
	_ = os.Remove(filepath.Join(root, "System/Keep.txt"))
	_, err = VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, d)
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != FindingUnexplainedRemoved {
		t.Fatalf("expected FindingUnexplainedRemoved, got %v", err)
	}
	writeFile(t, root, "System/Keep.txt", "keep")

	// 5. Corrupt a declared modified file -> MUST fail with sha_mismatch.
	writeFile(t, root, "System/Edit.bin", "corrupted-edit")
	_, err = VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, d)
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != FindingSHAMismatch {
		t.Fatalf("expected FindingSHAMismatch, got %v", err)
	}
	writeFile(t, root, "System/Edit.bin", "patched-edit")

	// 6. Declare a phantom added file not on disk -> MUST fail with missing_added.
	dPhantom := *d
	dPhantom.Entries = append(append([]Entry{}, d.Entries...), Entry{
		Path: "usr/lib/ghost.dylib", Verb: VerbAdded, Patch: "ghost", SHA256: sha("ghost"),
	})
	dPhantom.Canonicalize()
	_, err = VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, &dPhantom)
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != FindingMissingAdded {
		t.Fatalf("expected FindingMissingAdded, got %v", err)
	}

	// 7. Re-create a file declared removed -> MUST fail with still_present.
	writeFile(t, root, "System/Folded.dylib", "orig-folded")
	_, err = VerifyRoot(ctx, stock, root, DefaultIgnorePrefixes, d)
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != FindingStillPresent {
		t.Fatalf("expected FindingStillPresent, got %v", err)
	}
}

func TestDiff(t *testing.T) {
	a := &Delta{
		Schema: 1, Part: PartEFI,
		Entries: []Entry{
			{Path: "EFI/OC/OpenCore.efi", Verb: VerbAdded, Patch: "opencore-base", SHA256: sha("oc1")},
			{Path: "EFI/OC/config.plist", Verb: VerbAdded, Patch: "opencore-mbp92", SHA256: sha("cfg1")},
		},
	}
	b := &Delta{
		Schema: 1, Part: PartEFI,
		Entries: []Entry{
			{Path: "EFI/OC/OpenCore.efi", Verb: VerbAdded, Patch: "opencore-base", SHA256: sha("oc1")},
			{Path: "EFI/OC/config.plist", Verb: VerbAdded, Patch: "opencore-mbp92", SHA256: sha("cfg2")},
			{Path: "EFI/OC/Kexts/Lilu.kext", Verb: VerbAdded, Patch: "opencore-base", SHA256: sha("lilu")},
		},
	}
	a.Canonicalize()
	b.Canonicalize()
	diff := Diff(a, b)
	if diff.Equal() {
		t.Fatal("expected non-equal diff")
	}
	if diff.SameCount != 1 || len(diff.Changed) != 1 || len(diff.OnlyB) != 1 || len(diff.OnlyA) != 0 {
		t.Fatalf("unexpected diff: %+v", diff)
	}
	if !Diff(a, a).Equal() {
		t.Fatal("expected self-diff to be equal")
	}
}

func TestLedgerPreservesModeOnlyChanges(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "tool", "same bytes")
	stock, err := SnapshotRoot(t.Context(), PartSystem, "", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	led := NewLedger("", "", "")
	led.AttachStock(stock)
	for _, mode := range []string{"755", "0700"} {
		if err := led.RecordInstall(PartSystem, Entry{Path: "tool", Patch: "permissions", Mode: mode, SHA256: sha("same bytes"), Ops: []string{"chmod"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "tool"), 0700); err != nil {
		t.Fatal(err)
	}
	d, err := led.Build(PartSystem)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRoot(t.Context(), stock, root, nil, d); err != nil {
		t.Fatal(err)
	}
}

func TestRecordRemoveNonStockTransientFileIsNoOp(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "EFI/OC/config.plist", "stock")
	stock, err := SnapshotRoot(t.Context(), PartEFI, "", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	led := NewLedger("", "", "")
	led.AttachStock(stock)
	if err := led.RecordRemove(PartEFI, "EFI/OC/._config.plist", "hao-opencore", "appledouble cleanup", StatusTested); err != nil {
		t.Fatal(err)
	}
	d, err := led.Build(PartEFI)
	if err != nil {
		t.Fatalf("Build after transient remove: %v", err)
	}
	if len(d.Entries) != 0 {
		t.Fatalf("expected 0 entries for non-stock remove, got %+v", d.Entries)
	}
}
