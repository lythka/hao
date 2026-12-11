package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestV3CommandsOnHD4000Planes(t *testing.T) {
	patchesDir := filepath.Join("..", "..", "..", "patches")

	// 1. v3 check
	var out bytes.Buffer
	cmd := v3Cmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"check", "--dir", patchesDir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("v3 check failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "hd4000-planes") || !strings.Contains(out.String(), "ok:") {
		t.Fatalf("unexpected v3 check output:\n%s", out.String())
	}

	// 2. v3 digest
	out.Reset()
	cmd = v3Cmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"digest", filepath.Join(patchesDir, "hd4000-planes.patch.json")})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("v3 digest failed: %v", err)
	}
	digest := strings.TrimSpace(out.String())
	if len(digest) != 64 {
		t.Fatalf("expected 64-char hex digest, got %q", digest)
	}

	// 3. v3 plan matching MacBookPro9,2
	out.Reset()
	cmd = v3Cmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{
		"plan", "--dir", patchesDir,
		"--os", "26B131", "--donor", "25G342", "--gpu", "intel-ivb",
		"--release", "--require-proof", "--json",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("v3 plan failed: %v\n%s", err, out.String())
	}
	var parsed struct {
		Selected []struct {
			Patch struct {
				ID string `json:"id"`
			} `json:"patch"`
			ContentDigest string `json:"content_digest"`
		} `json:"selected"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal v3 plan JSON: %v", err)
	}
	if len(parsed.Selected) != 1 || parsed.Selected[0].Patch.ID != "hd4000-planes" || parsed.Selected[0].ContentDigest != digest {
		t.Fatalf("unexpected v3 plan result: %+v", parsed)
	}

	// 4. v3 plan with --disable excludes hd4000-planes
	out.Reset()
	cmd = v3Cmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{
		"plan", "--dir", patchesDir,
		"--os", "26B131", "--donor", "25G342", "--gpu", "intel-ivb",
		"--disable", "hd4000-planes", "--json",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("v3 plan --disable failed: %v", err)
	}
	parsed.Selected = nil
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal v3 plan --disable JSON: %v", err)
	}
	if len(parsed.Selected) != 0 {
		t.Fatalf("expected 0 selected when hd4000-planes disabled, got %+v", parsed.Selected)
	}
}
