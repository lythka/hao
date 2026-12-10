package make

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// signToken matches CLI flags after `codesign` in shell or Python hook lines, matching edit-engine/src/signlint.py.
// Go's regexp lacks lookbehind, so we capture the preceding character (or start-of-string) in group 1 and the flag in group 2.
var signToken = regexp.MustCompile(`(?:^|[^\w$])['"]?(--?[A-Za-z][-\w]*(?:=[\w,]+)?)['"]?`)

type signingCall struct {
	line         int
	entitlements bool
	preserve     map[string]bool
}

type lintSign struct {
	Identifier       string         `json:"identifier"`
	Preserve         []string       `json:"preserve"`
	EntitlementsFrom map[string]any `json:"entitlements_from"`
}

func hookFiles(recipeDir string) []string {
	var out []string
	for _, h := range []string{"apply.sh", "hook.sh"} {
		p := filepath.Join(recipeDir, h)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			out = append(out, p)
		}
	}
	srcDir := filepath.Join(recipeDir, "src")
	if info, err := os.Stat(srcDir); err == nil && info.IsDir() {
		var extra []string
		_ = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() == "make" {
				return nil
			}
			ext := filepath.Ext(d.Name())
			if ext == ".sh" || ext == ".py" || ext == "" {
				extra = append(extra, path)
			}
			return nil
		})
		slices.Sort(extra)
		out = append(out, extra...)
	}
	return out
}

func signingCalls(text string) []signingCall {
	var calls []signingCall
	for i, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, "codesign") || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		_, rest, _ := strings.Cut(line, "codesign")
		matches := signToken.FindAllStringSubmatch(rest, -1)
		tokens := make(map[string]bool, len(matches))
		preserve := map[string]bool{}
		for _, m := range matches {
			tok := m[1]
			tokens[tok] = true
			if val, ok := strings.CutPrefix(tok, "--preserve-metadata="); ok {
				for _, part := range strings.Split(val, ",") {
					if part != "" {
						preserve[part] = true
					}
				}
			}
		}
		if !tokens["-s"] || tokens["-d"] || tokens["-dv"] || tokens["--verify"] {
			continue
		}
		calls = append(calls, signingCall{
			line:         i + 1,
			entitlements: tokens["--entitlements"],
			preserve:     preserve,
		})
	}
	return calls
}

func signedSpecs(recipeDir string) []lintSign {
	raw, err := os.ReadFile(filepath.Join(recipeDir, "patch.json"))
	if err != nil {
		return nil
	}
	var pj struct {
		Files []struct {
			Edits   json.RawMessage `json:"edits"`
			Changes json.RawMessage `json:"changes"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &pj); err != nil {
		return nil
	}
	var out []lintSign
	for _, f := range pj.Files {
		specRaw := f.Edits
		if len(specRaw) == 0 {
			specRaw = f.Changes
		}
		if len(specRaw) == 0 {
			continue
		}
		var rels []string
		var single string
		if json.Unmarshal(specRaw, &single) == nil && single != "" {
			rels = []string{single}
		} else {
			_ = json.Unmarshal(specRaw, &rels)
		}
		for _, rel := range rels {
			b, err := os.ReadFile(filepath.Join(recipeDir, rel))
			if err != nil {
				continue
			}
			var sp struct {
				Sign *lintSign `json:"sign"`
			}
			if json.Unmarshal(b, &sp) == nil && sp.Sign != nil {
				out = append(out, *sp.Sign)
			}
		}
	}
	return out
}

// LintSigning checks that a recipe's hook scripts do not sign with entitlements or preserved metadata
// that no declared signed edit/change spec of the recipe accounts for.
func LintSigning(recipeDir string) []string {
	specs := signedSpecs(recipeDir)
	if len(specs) == 0 {
		return nil
	}
	parent := filepath.Dir(recipeDir)
	recipeName := filepath.Base(recipeDir)
	var bad []string
	for _, path := range hookFiles(recipeDir) {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(parent, path)
		if err != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)
		for _, call := range signingCalls(string(b)) {
			where := fmt.Sprintf("%s:%d", rel, call.line)
			if call.entitlements {
				ok := false
				for _, s := range specs {
					if len(s.EntitlementsFrom) > 0 {
						ok = true
						break
					}
				}
				if !ok {
					bad = append(bad, fmt.Sprintf(`%s signs with --entitlements FILE, but no signed spec of %s has "entitlements_from"`, where, recipeName))
				}
			}
			if len(call.preserve) > 0 {
				ok := false
				for _, s := range specs {
					have := map[string]bool{}
					for _, p := range s.Preserve {
						have[p] = true
					}
					if s.Identifier != "" {
						have["identifier"] = true
					}
					all := true
					for need := range call.preserve {
						if !have[need] {
							all = false
							break
						}
					}
					if all {
						ok = true
						break
					}
				}
				if !ok {
					keys := make([]string, 0, len(call.preserve))
					for k := range call.preserve {
						keys = append(keys, k)
					}
					slices.Sort(keys)
					bad = append(bad, fmt.Sprintf("%s keeps the input's %s, but no signed spec of %s preserves them", where, strings.Join(keys, ", "), recipeName))
				}
			}
		}
	}
	return bad
}
