package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/engine/delta"
)

func TestDeltaCLIEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "root")
	if err := os.MkdirAll(filepath.Join(rootDir, "usr/lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "usr/lib/stock.dylib"), []byte("stock"), 0o644); err != nil {
		t.Fatal(err)
	}
	stockPath := filepath.Join(tmp, "system.stock.json")
	deltaPath := filepath.Join(tmp, "system.delta.json")

	run := func(args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := deltaCmd()
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	// 1. Snapshot pristine stock root.
	out, err := run("snapshot", "--part", "system", "--os-build", "26B131", "--root", rootDir, "--out", stockPath)
	if err != nil {
		t.Fatalf("snapshot failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok: system stock snapshot (1 entries") {
		t.Fatalf("unexpected snapshot output: %s", out)
	}

	// 2. Add a declared file and write delta.json.
	addedBytes := []byte("hd4000-shim")
	if err := os.WriteFile(filepath.Join(rootDir, "usr/lib/libhd4000.dylib"), addedBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(addedBytes)
	d := &delta.Delta{
		Schema:  1,
		Part:    delta.PartSystem,
		OSBuild: "26B131",
		Entries: []delta.Entry{{
			Path:   "usr/lib/libhd4000.dylib",
			Verb:   delta.VerbAdded,
			Patch:  "hd4000-planes",
			SHA256: hex.EncodeToString(sum[:]),
		}},
	}
	if err := d.WriteFile(deltaPath); err != nil {
		t.Fatal(err)
	}

	// 3. Inspect delta.json.
	out, err = run("inspect", deltaPath)
	if err != nil {
		t.Fatalf("inspect failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "added    usr/lib/libhd4000.dylib") {
		t.Fatalf("unexpected inspect output: %s", out)
	}

	// 4. Verify passes with 0 unexplained diffs.
	out, err = run("verify", "--stock", stockPath, "--root", rootDir, "--delta", deltaPath)
	if err != nil {
		t.Fatalf("verify failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "0 unexplained diffs") {
		t.Fatalf("unexpected verify output: %s", out)
	}

	// 5. Self-diff reports equal.
	out, err = run("diff", deltaPath, deltaPath)
	if err != nil {
		t.Fatalf("diff failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "equal (1 entries)") {
		t.Fatalf("unexpected diff output: %s", out)
	}

	// 6. Drop an undeclared file -> verify MUST fail.
	if err := os.WriteFile(filepath.Join(rootDir, "usr/lib/stray.dylib"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run("verify", "--stock", stockPath, "--root", rootDir, "--delta", deltaPath); err == nil {
		t.Fatal("expected verify to fail on undeclared stray file")
	}
}
