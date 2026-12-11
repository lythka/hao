package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseCLICommands(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	inputsDir := filepath.Join(repoRoot, "release", "inputs")
	cacheReqsDir := filepath.Join(repoRoot, "release", "cache-requests")

	// 1. release inputs check
	var out bytes.Buffer
	cmd := releaseCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"inputs", "check", "--dir", inputsDir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("release inputs check failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "121 input rows valid") {
		t.Fatalf("unexpected release inputs check output:\n%s", out.String())
	}

	// 2. release plan --json
	out.Reset()
	cmd = releaseCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"plan", "--inputs", inputsDir, "--cache-requests", cacheReqsDir, "--tag", "v0.1.0", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("release plan failed: %v\n%s", err, out.String())
	}
	var plan struct {
		Schema        int `json:"schema"`
		Bundles       []struct{ Name string } `json:"bundles"`
		CacheRequests []struct{ Kind string } `json:"cache_requests"`
	}
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("unmarshal release plan JSON: %v", err)
	}
	if plan.Schema != 2 || len(plan.Bundles) != 4 || len(plan.CacheRequests) != 3 {
		t.Fatalf("unexpected release plan: %+v", plan)
	}

	// 3. release cut --assembly generic-26B131 --json (verifies exact kit.RequiredRows closure)
	out.Reset()
	cmd = releaseCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"cut", "--top", repoRoot, "--assembly", "generic-26B131", "--version", "v0.1.0", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("release cut failed: %v\n%s", err, out.String())
	}
	var cut struct {
		RequiredRows int `json:"required_rows"`
		Manifest     struct {
			Schema int `json:"schema"`
		} `json:"manifest"`
	}
	if err := json.Unmarshal(out.Bytes(), &cut); err != nil {
		t.Fatalf("unmarshal release cut JSON: %v", err)
	}
	if cut.Manifest.Schema != 2 || cut.RequiredRows < 20 {
		t.Fatalf("unexpected release cut result: %+v", cut)
	}
}
