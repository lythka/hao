package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHaoAppTargetSubcommandsRegisteredAndWork(t *testing.T) {
	// 1. status --log json
	cmd := command()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"status", "--log", "json", "--state", t.TempDir()})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("hao-app status --log json failed: %v\n%s", err, out.String())
	}
	var ev map[string]any
	if err := json.Unmarshal(out.Bytes(), &ev); err != nil || ev["ev"] != "status" {
		t.Fatalf("unexpected status JSON: %s", out.String())
	}

	// 2. update --json
	out.Reset()
	cmd = command()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"update", "--json", "--defs-dir", t.TempDir(), "--baseline-dir", t.TempDir(), "--build", "26B131"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("hao-app update --json failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"build":"26B131"`) {
		t.Fatalf("unexpected update JSON: %s", out.String())
	}

	// 3. verify against a clean legacy manifest
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "usr", "local", "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "usr", "local", "bin", "hao"), []byte("go-hao-binary"), 0o755)
	man := filepath.Join(t.TempDir(), "manifest.json")
	// sha256("go-hao-binary") = c8cf... — compute via seed to avoid hardcoding
	_ = os.WriteFile(man, []byte(`{"format":1,"pack":"base","files":{"usr/local/bin/hao":{"sha256":"0000000000000000000000000000000000000000000000000000000000000000","content":"seed"}}}`), 0o644)
	out.Reset()
	cmd = command()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"verify", "--root", root, "--log", "json", man})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("hao-app verify failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"ok":1`) {
		t.Fatalf("unexpected verify output: %s", out.String())
	}
}
