package release_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/release"
)

func TestMigrateLegacyInputsAndPlan4Bundles(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	rows, err := release.MigrateLegacyInputs(repoRoot)
	if err != nil {
		t.Fatalf("MigrateLegacyInputs: %v", err)
	}
	if len(rows) != 121 {
		t.Fatalf("expected 121 migrated rows matching release/release-classes.json, got %d", len(rows))
	}

	// Verify all 8 content classes are represented.
	classCounts := map[string]int{}
	for _, r := range rows {
		classCounts[r.Class]++
	}
	for _, cls := range release.AllClasses {
		if classCounts[cls] == 0 {
			t.Fatalf("expected at least 1 row in class %q, got 0", cls)
		}
	}

	// Plan the 4 universal bundles and verify NO harvested, private-input, dev-local, or pending rows ship.
	cacheReqs := []release.CacheRequestRef{
		{Kind: "icons", Path: "release/cache-requests/icons.json", SHA256: strings.Repeat("1", 64)},
		{Kind: "seeds", Path: "release/cache-requests/seeds.json", SHA256: strings.Repeat("2", 64)},
		{Kind: "shaders", Path: "release/cache-requests/shaders.json", SHA256: strings.Repeat("3", 64)},
	}
	plan, err := release.PlanRelease("v0.1.0", "deadbeef", rows, cacheReqs)
	if err != nil {
		t.Fatalf("PlanRelease: %v", err)
	}
	if len(plan.Bundles) != 4 {
		t.Fatalf("expected 4 universal bundles, got %d", len(plan.Bundles))
	}

	byName := map[string]*release.InputRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	publishedOurs := 0
	for _, b := range plan.Bundles {
		for _, rowName := range b.Rows {
			r := byName[rowName]
			if r == nil || r.Class != release.ClassOurs {
				t.Fatalf("bundle %s contains non-ours row %q (class=%v)", b.Name, rowName, r)
			}
			publishedOurs++
		}
	}
	if publishedOurs != classCounts[release.ClassOurs] {
		t.Fatalf("published ours rows %d != total ours rows %d", publishedOurs, classCounts[release.ClassOurs])
	}
	if len(plan.MadeOnMac) != classCounts[release.ClassMadeOnMac] {
		t.Fatalf("made_on_mac count %d != %d", len(plan.MadeOnMac), classCounts[release.ClassMadeOnMac])
	}
	if len(plan.Downloads) != classCounts[release.ClassDownload] {
		t.Fatalf("downloads count %d != %d", len(plan.Downloads), classCounts[release.ClassDownload])
	}
}

func TestDeterministicTarZstAndSHA256SUMS(t *testing.T) {
	dir := t.TempDir()
	files := []release.ArchiveFile{
		{Path: "bin/hao-stub", Data: []byte("stub-binary"), Executable: true},
		{Path: "README.txt", Data: []byte("hello world"), Executable: false},
	}
	out1 := filepath.Join(dir, "a.tar.zst")
	out2 := filepath.Join(dir, "b.tar.zst")

	sha1, sz1, err := release.WriteDeterministicTarZst(out1, files)
	if err != nil {
		t.Fatalf("WriteDeterministicTarZst(1): %v", err)
	}
	// Reverse input slice order and verify identical archive digest!
	sha2, sz2, err := release.WriteDeterministicTarZst(out2, []release.ArchiveFile{files[1], files[0]})
	if err != nil {
		t.Fatalf("WriteDeterministicTarZst(2): %v", err)
	}
	if sha1 != sha2 || sz1 != sz2 {
		t.Fatalf("tar.zst not deterministic: (%s, %d) != (%s, %d)", sha1, sz1, sha2, sz2)
	}

	sums := release.FormatSHA256SUMS(map[string]string{
		"a.tar.zst": sha1,
		"b.tar.zst": sha2,
	})
	if err := release.VerifySHA256SUMS(dir, []byte(sums)); err != nil {
		t.Fatalf("VerifySHA256SUMS failed: %v", err)
	}

	// Corrupt one byte and verify refusal.
	raw, _ := os.ReadFile(out1)
	raw[len(raw)-1] ^= 0xff
	_ = os.WriteFile(out1, raw, 0o644)
	if err := release.VerifySHA256SUMS(dir, []byte(sums)); err == nil {
		t.Fatalf("expected VerifySHA256SUMS to fail on corrupted file")
	}
}

func TestRefusesHarvestedOrPrivateRowInPublicBundle(t *testing.T) {
	for _, cls := range []string{release.ClassHarvested, release.ClassPrivateInput, release.ClassDevLocal, release.ClassPending} {
		row := &release.InputRow{
			Schema: 1,
			Name:   "forbidden_row",
			Class:  cls,
			Bundle: release.BundlePayloads,
			Reason: "test",
		}
		if err := row.Validate(); err == nil {
			t.Fatalf("expected class=%s with Bundle set to be refused", cls)
		}
	}
}
