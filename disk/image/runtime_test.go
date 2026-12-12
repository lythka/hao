package image

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

func TestApplyRuntimeEmbedPlanRecordsHardLinkAliases(t *testing.T) {
	sys := t.TempDir()
	stage := t.TempDir()

	orig := filepath.Join(sys, "usr/sbin/quotaoff")
	alias := filepath.Join(sys, "usr/sbin/quotaon")
	if err := os.MkdirAll(filepath.Dir(orig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orig, []byte("original-arm64e"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(orig, alias); err != nil {
		t.Fatal(err)
	}

	merged := []byte("combined-fat-with-x86-stub")
	staged := filepath.Join(stage, "usr/sbin/quotaoff")
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, merged, 0o755); err != nil {
		t.Fatal(err)
	}

	led := delta.NewLedger("26B131", "25G342", "mbp92")
	plan := &producer.RuntimeEmbedPlan{
		Rewrites:       []string{"usr/sbin/quotaoff"},
		RewriteAliases: []string{"usr/sbin/quotaon"},
	}
	if err := ApplyRuntimeEmbedPlan(t.Context(), stage, sys, plan, led, "hao-runtime"); err != nil {
		t.Fatalf("ApplyRuntimeEmbedPlan: %v", err)
	}

	st1, err := os.Lstat(orig)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := os.Lstat(alias)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(st1, st2) {
		t.Fatal("hard link inode was broken by ApplyRuntimeEmbedPlan")
	}
	doc, err := led.Build(delta.PartSystem)
	if err != nil {
		t.Fatalf("led.Build: %v", err)
	}
	byPath := map[string]delta.Entry{}
	for _, e := range doc.Entries {
		byPath[e.Path] = e
	}
	wantSHA := work.SHA256(merged)
	for _, rel := range []string{"usr/sbin/quotaoff", "usr/sbin/quotaon"} {
		raw, err := os.ReadFile(filepath.Join(sys, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if work.SHA256(raw) != wantSHA {
			t.Fatalf("%s: content sha = %s, want %s", rel, work.SHA256(raw), wantSHA)
		}
		e, ok := byPath[rel]
		if !ok {
			t.Fatalf("%s: missing from delta ledger", rel)
		}
		if e.SHA256 != wantSHA {
			t.Fatalf("%s: ledger sha = %s, want %s", rel, e.SHA256, wantSHA)
		}
	}
}
