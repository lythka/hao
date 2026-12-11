package ci_test

import (
	"bufio"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const repoModulePrefix = "github.com/lythka/hao"

// TestProducerFamilyIsolation enforces that producer families under producers/
// do not import one another. Only producers/edit/codesig (the shared Mach-O
// signing helper) may be imported across families.
func TestProducerFamilyIsolation(t *testing.T) {
	producersRoot := filepath.Join("..", "producers")
	fset := token.NewFileSet()

	err := filepath.WalkDir(producersRoot, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(producersRoot, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 2 {
			return nil
		}
		srcFamily := parts[0]

		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			target := strings.Trim(imp.Path.Value, `"`)
			const prefix = repoModulePrefix + "/producers/"
			if !strings.HasPrefix(target, prefix) {
				continue
			}
			dstRel := strings.TrimPrefix(target, prefix)
			dstFamily := strings.SplitN(dstRel, "/", 2)[0]
			if dstFamily == srcFamily {
				continue
			}
			if dstRel == "edit/codesig" {
				continue
			}
			t.Errorf("producers/%s: forbidden cross-family producer import %s -> %s", filepath.ToSlash(rel), srcFamily, dstRel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk producers/: %v", err)
	}
}

// TestModuleGraphInvariants verifies that the 5 layer go.mod files preserve
// the compile-time module dependency rules (Standard A4):
//   - core: zero dependencies (stdlib only)
//   - disk: only core among repo modules
//   - producers: only core among repo modules
//   - plan: only core and disk among repo modules
//   - screens: only core and plan directly (disk may appear only as // indirect via plan); never producers or root
func TestModuleGraphInvariants(t *testing.T) {
	type rule struct {
		dir            string
		forbidAllDeps  bool
		allowedDirect  map[string]bool
		allowedIndir   map[string]bool
	}
	rules := []rule{
		{
			dir:           "core",
			forbidAllDeps: true,
		},
		{
			dir:           "disk",
			allowedDirect: map[string]bool{repoModulePrefix + "/core": true},
		},
		{
			dir:           "producers",
			allowedDirect: map[string]bool{repoModulePrefix + "/core": true},
		},
		{
			dir: "plan",
			allowedDirect: map[string]bool{
				repoModulePrefix + "/core": true,
				repoModulePrefix + "/disk": true,
			},
		},
		{
			dir: "screens",
			allowedDirect: map[string]bool{
				repoModulePrefix + "/core": true,
				repoModulePrefix + "/plan": true,
			},
			allowedIndir: map[string]bool{
				repoModulePrefix + "/disk": true,
			},
		},
	}

	for _, r := range rules {
		modFile := filepath.Join("..", r.dir, "go.mod")
		f, err := os.Open(modFile)
		if err != nil {
			t.Fatalf("open %s: %v", modFile, err)
		}
		inRequire := false
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			raw := sc.Text()
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.HasPrefix(trimmed, "//") {
				continue
			}
			if strings.HasPrefix(trimmed, "require (") {
				inRequire = true
				continue
			}
			if inRequire && trimmed == ")" {
				inRequire = false
				continue
			}
			var spec string
			if strings.HasPrefix(trimmed, "require ") && !strings.HasSuffix(trimmed, "(") {
				spec = strings.TrimSpace(strings.TrimPrefix(trimmed, "require "))
			} else if inRequire {
				spec = trimmed
			} else {
				continue
			}
			indirect := strings.Contains(spec, "// indirect")
			codePart := spec
			if idx := strings.Index(codePart, "//"); idx >= 0 {
				codePart = strings.TrimSpace(codePart[:idx])
			}
			fields := strings.Fields(codePart)
			if len(fields) < 2 {
				continue
			}
			dep := fields[0]
			if r.forbidAllDeps {
				t.Errorf("%s/go.mod must have zero dependencies (stdlib only), found %s", r.dir, dep)
				continue
			}
			if !strings.HasPrefix(dep, repoModulePrefix) {
				continue
			}
			if indirect {
				if !r.allowedDirect[dep] && !r.allowedIndir[dep] {
					t.Errorf("%s/go.mod has forbidden indirect repo dependency %s", r.dir, dep)
				}
			} else {
				if !r.allowedDirect[dep] {
					t.Errorf("%s/go.mod has forbidden direct repo dependency %s", r.dir, dep)
				}
			}
		}
		_ = f.Close()
		if err := sc.Err(); err != nil {
			t.Fatalf("scan %s: %v", modFile, err)
		}
	}
}

// TestOnlyWiringImportsRegister verifies that internal/register is only
// imported by cmd/ entrypoints and ci/ integration tests.
func TestOnlyWiringImportsRegister(t *testing.T) {
	root := ".."
	fset := token.NewFileSet()
	const regPkg = repoModulePrefix + "/internal/register"

	for _, dir := range []string{"core", "disk", "producers", "plan", "screens", "internal"} {
		abs := filepath.Join(root, dir)
		if _, err := os.Stat(abs); err != nil {
			continue
		}
		err := filepath.WalkDir(abs, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			for _, imp := range file.Imports {
				if strings.Trim(imp.Path.Value, `"`) == regPkg {
					t.Errorf("%s must not import %s (only cmd/ and ci/ may wire producers)", filepath.ToSlash(rel), regPkg)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}
