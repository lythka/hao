package make

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLintRecipe(t *testing.T, hook string, specs map[string]map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "kc-hook.sh"), []byte(hook), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "edits"), 0o755); err != nil {
		t.Fatal(err)
	}
	var files []map[string]any
	for name, sign := range specs {
		body, _ := json.Marshal(map[string]any{"format": 1, "path": "usr/bin/x", "sign": sign})
		if err := os.WriteFile(filepath.Join(dir, "edits", name), body, 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, map[string]any{"path": "usr/bin/x", "edits": "edits/" + name})
	}
	pj, _ := json.Marshal(map[string]any{"files": files})
	if err := os.WriteFile(filepath.Join(dir, "patch.json"), pj, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLintSigningEntitlements(t *testing.T) {
	hook := `codesign -f -s - -i "$ID" --entitlements "$W/e.plist" "$WS"` + "\n"
	bad := writeLintRecipe(t, hook, map[string]map[string]any{
		"a.json": {"mode": "adhoc", "identifier": "com.apple.WindowServer"},
	})
	if got := strings.Join(LintSigning(bad), " "); !strings.Contains(got, "--entitlements") {
		t.Fatalf("expected --entitlements problem, got %q", got)
	}
	good := writeLintRecipe(t, hook, map[string]map[string]any{
		"a.json": {"mode": "adhoc", "identifier": "com.apple.WindowServer", "entitlements_from": map[string]any{"kind": "apple", "path": "x"}},
	})
	if got := LintSigning(good); len(got) != 0 {
		t.Fatalf("expected no problems, got %v", got)
	}
}

func TestLintSigningPreserveMetadata(t *testing.T) {
	hook := "run('codesign', '-f', '-s', '-', '-i', ident, '--preserve-metadata=entitlements,flags,runtime', f)\n"
	bad := writeLintRecipe(t, hook, map[string]map[string]any{
		"a.json": {"mode": "adhoc", "preserve": []string{"identifier"}},
	})
	if got := strings.Join(LintSigning(bad), " "); !strings.Contains(got, "entitlements, flags, runtime") {
		t.Fatalf("expected preserve problem, got %q", got)
	}
	good := writeLintRecipe(t, hook, map[string]map[string]any{
		"a.json": {"mode": "adhoc", "preserve": []string{"identifier", "entitlements", "flags", "runtime"}},
	})
	if got := LintSigning(good); len(got) != 0 {
		t.Fatalf("expected no problems, got %v", got)
	}
}

func TestLintSigningIgnoresCommentsAndVerify(t *testing.T) {
	hook := "# codesign -f -s - --entitlements foo bar\ncodesign -dv --entitlements :- foo\ncodesign --verify foo\n"
	dir := writeLintRecipe(t, hook, map[string]map[string]any{
		"a.json": {"mode": "adhoc"},
	})
	if got := LintSigning(dir); len(got) != 0 {
		t.Fatalf("expected comments and verify calls to be ignored, got %v", got)
	}
}

func TestLintSigningRepoRecipes(t *testing.T) {
	patchesDir := filepath.Join("..", "..", "..", "patches")
	entries, err := os.ReadDir(patchesDir)
	if err != nil {
		t.Fatalf("read patches dir: %v", err)
	}
	var bad []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(patchesDir, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "patch.json")); err == nil {
			bad = append(bad, LintSigning(dir)...)
		}
	}
	if len(bad) != 0 {
		t.Fatalf("signing lint problems in repo recipes:\n%s", strings.Join(bad, "\n"))
	}
}
