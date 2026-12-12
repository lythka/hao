package cryptex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	coreart "github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/cryptex/seal/cachefix"
)

func TestSealedCacheKeySensitivity(t *testing.T) {
	stamps := map[string]string{
		producer.OpCryptexSeal:         string(coreart.DigestBytes([]byte("seal-v1"))),
		producer.OpRuntimeCryptexEmbed: string(coreart.DigestBytes([]byte("embed-v1"))),
	}
	baseStep := &Step{
		KitInputsDigest: "kit-digest-1",
		ProducerStamps:  stamps,
		Target:          cachefix.Target{Model: "MacBookPro9,2", Data: []byte(`{"model":"MacBookPro9,2","display":"old"}`)},
	}
	baseRebuild := &rebuild{
		text:      []byte(`{"cache_uuid":"abc","files":{"dyld_shared_cache_x86_64":"111"}}`),
		inventory: pyjson.New().Set("format", int64(1)).Set("files", []any{}),
		digests:   map[string]string{"builder": "aaa", "catalog": "bbb"},
		reviewed:  &reviewed{required: []string{"usr/lib/foo.dylib"}, companions: []string{}, notLoaded: []string{}},
	}
	sysA := map[string]string{"/usr/lib/foo.dylib": "hash-a"}
	sysB := map[string]string{"/usr/lib/foo.dylib": "hash-b"}

	k1 := baseStep.sealedCacheKey(baseRebuild, sysA)
	k1Again := baseStep.sealedCacheKey(baseRebuild, sysA)
	if k1 != k1Again || len(k1) != 64 {
		t.Fatalf("key not deterministic: %q vs %q", k1, k1Again)
	}
	if k2 := baseStep.sealedCacheKey(baseRebuild, sysB); k2 == k1 {
		t.Fatal("key must change when a System source file digest changes")
	}
	step2 := *baseStep
	step2.KitInputsDigest = "kit-digest-2"
	if k3 := step2.sealedCacheKey(baseRebuild, sysA); k3 == k1 {
		t.Fatal("key must change when KitInputsDigest changes")
	}

	// Changing unrelated target model/metadata (no model_gates) must NOT invalidate the key.
	stepUnrelated := *baseStep
	stepUnrelated.Target = cachefix.Target{Model: "SyntheticMac99,1", Data: []byte(`{"model":"SyntheticMac99,1","display":"new"}`)}
	if k4 := stepUnrelated.sealedCacheKey(baseRebuild, sysA); k4 != k1 {
		t.Fatalf("unrelated target metadata/model change unexpectedly invalidated key: %s != %s", k4, k1)
	}

	// Enabling a real model_gates setting MUST invalidate the key.
	stepGate := *baseStep
	stepGate.Target = cachefix.Target{Model: "MacBookPro9,2", Data: []byte(`{"model_gates":{"renamed":"NacBookPro9,2"}}`)}
	if kGate := stepGate.sealedCacheKey(baseRebuild, sysA); kGate == k1 || kGate == "" {
		t.Fatalf("model_gates setting did not invalidate key: %q vs %q", kGate, k1)
	}

	// Changing a contributing producer stamp MUST invalidate the key.
	stepImpl := *baseStep
	stepImpl.ProducerStamps = map[string]string{
		producer.OpCryptexSeal:         string(coreart.DigestBytes([]byte("seal-v2"))),
		producer.OpRuntimeCryptexEmbed: stamps[producer.OpRuntimeCryptexEmbed],
	}
	if kImpl := stepImpl.sealedCacheKey(baseRebuild, sysA); kImpl == k1 || kImpl == "" {
		t.Fatalf("contributing producer stamp change did not invalidate key: %q vs %q", kImpl, k1)
	}

	// Changing helper binary digest (builder) MUST invalidate the key.
	rebuildV2 := *baseRebuild
	rebuildV2.digests = map[string]string{"builder": "ccc", "catalog": "bbb"}
	if kHelper := baseStep.sealedCacheKey(&rebuildV2, sysA); kHelper == k1 || kHelper == "" {
		t.Fatalf("helper binary digest change did not invalidate key: %q vs %q", kHelper, k1)
	}

	// Missing producer stamps MUST disable cache reuse (return "").
	stepNoStamps := *baseStep
	stepNoStamps.ProducerStamps = nil
	if kEmpty := stepNoStamps.sealedCacheKey(baseRebuild, sysA); kEmpty != "" {
		t.Fatalf("expected empty key when ProducerStamps are missing, got %q", kEmpty)
	}
}

func TestSealedCacheSaveAndPrune(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cryptex-v1")
	osWork := filepath.Join(dir, "os.dmg")
	appWork := filepath.Join(dir, "app.dmg")
	if err := os.WriteFile(osWork, []byte("sealed-os-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appWork, []byte("sealed-app-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := &Step{
		SealedCacheDir: cacheDir,
		now:            func() time.Time { return now },
		Tools:          Tools{Say: func(string) {}},
	}
	counts := pyjson.New().Set("seal", "ok")
	app := pyjson.New().Set("image", "sealed-app")
	f := &family{
		rebuilt: &artifact{roots: []string{"usr/lib/foo.dylib"}, providers: map[string]string{"usr/lib/foo.dylib": "abc"}},
		images:  []string{"/usr/lib/foo.dylib"},
		record:  pyjson.New().Set("artifact", "family"),
	}

	keys := []string{
		work.SHA256([]byte("k1")),
		work.SHA256([]byte("k2")),
		work.SHA256([]byte("k3")),
	}
	for i, k := range keys {
		now = now.Add(time.Minute)
		s.saveSealedCache(context.Background(), k, osWork, appWork, counts, app, f)
		entryDir := sealedCacheEntryDir(cacheDir, k)
		if _, err := os.Stat(filepath.Join(entryDir, "meta.json")); err != nil {
			t.Fatalf("key %d: missing meta.json: %v", i, err)
		}
		// Distinct mtimes so pruning order is deterministic on fast filesystems.
		mt := now.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(entryDir, mt, mt)
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxSealedCacheEntries {
		t.Fatalf("cache entries = %d, want %d after pruning", len(entries), maxSealedCacheEntries)
	}
	if _, err := os.Stat(sealedCacheEntryDir(cacheDir, keys[2])); err != nil {
		t.Fatalf("newest cache entry was unexpectedly pruned: %v", err)
	}
}

func TestAuditSystemView(t *testing.T) {
	sys := t.TempDir()
	body := []byte("framework-bytes")
	rel := "System/Library/Frameworks/Test.framework/Test"
	full := filepath.Join(sys, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, body, 0o644); err != nil {
		t.Fatal(err)
	}
	inv := pyjson.New().Set("files", []any{
		pyjson.New().Set("view", "system").Set("path", "/"+rel).Set("size", int64(len(body))).Set("sha256", work.SHA256(body)),
		pyjson.New().Set("view", "os").Set("path", "/System/Library/dyld/foo").Set("size", int64(4)).Set("sha256", "ignored"),
	})
	got, err := auditSystemView(context.Background(), inv, sys)
	if err != nil {
		t.Fatalf("auditSystemView: %v", err)
	}
	if got["/"+rel] != work.SHA256(body) {
		t.Fatalf("got digest %q, want %q", got["/"+rel], work.SHA256(body))
	}
	// Mutating the file must fail auditSystemView.
	if err := os.WriteFile(full, []byte("tampered-bytes!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := auditSystemView(context.Background(), inv, sys); err == nil {
		t.Fatal("expected auditSystemView to fail on modified system file")
	}
}
