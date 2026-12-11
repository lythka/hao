package ci_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "github.com/lythka/hao/"

// domainOf returns the architectural domain for a Go package path relative to module root.
// Top-level directories (cmd, cryptex, metal, ci) are their own domains; packages under
// internal/ are partitioned by their second path segment (internal/core, internal/engine,
// internal/image, internal/install, internal/ui).
func domainOf(pkg string) string {
	parts := strings.Split(pkg, "/")
	if parts[0] == "internal" && len(parts) >= 2 {
		return "internal/" + parts[1]
	}
	return parts[0]
}

// allowedDomain defines the target dependency boundaries between architectural domains.
var allowedDomain = map[string]map[string]bool{
	"cmd":                {"internal/ui": true, "internal/plan": true, "internal/disk": true, "internal/core": true, "internal/engine": true, "internal/image": true, "internal/install": true, "internal/producers": true, "cryptex": true, "metal": true},
	"internal/ui":        {"internal/core": true, "internal/plan": true},
	"internal/plan":      {"internal/core": true, "internal/disk": true},
	"internal/disk":      {"internal/core": true},
	"internal/image":     {"internal/core": true, "internal/engine": true, "cryptex": true, "metal": true},
	"internal/install":   {"internal/core": true, "internal/engine": true},
	"internal/engine":    {"internal/core": true},
	"internal/producers": {"internal/core": true, "internal/disk": true, "internal/engine": true, "internal/image": true, "internal/install": true, "cryptex": true, "metal": true},
	"cryptex":            {"internal/core": true},
	"metal":              {"internal/core": true},
	"internal/core":      {},
	"ci":                 {"internal/core": true, "internal/engine": true, "internal/producers": true},
}

// walkRoots are the repository roots scanned for Go packages.
var walkRoots = []string{"cmd", "internal", "cryptex", "metal", "ci"}

// m1LegacyEdges records exact pre-existing cross-domain imports preserved verbatim
// during the monorepo consolidation. Adding any new cross-boundary edge fails this
// test; retiring a legacy edge requires deleting its entry here so boundaries ratchet
// strictly tighter over time.
var m1LegacyEdges = map[string]bool{
	"internal/plan/detect -> internal/engine/recipe":       true,
	"internal/install/job -> internal/image/assemble":      true,
	"internal/install/job -> internal/image/kit":           true,
	"internal/install/job -> internal/image/place":         true,
	"internal/install/target -> internal/image/assemble":   true,
	"internal/install/target -> internal/image/kit/files":  true,
	"internal/engine/recipe -> internal/image/place":       true,
	// Transitional A3->A4 edges: packages slated to move into plan/ in Step 4 (where plan -> disk is allowed).
	"internal/engine/recipe -> internal/plan/jobs":            true,
	"internal/engine/schema3 -> internal/disk/vol":            true,
	"internal/image/assemble -> internal/disk/image":          true,
	"internal/image/assemble -> internal/disk/priv":           true,
	"internal/image/assemble -> internal/disk/vol":            true,
	"internal/image/assemble -> internal/plan/detect":         true,
	"internal/image/assemble -> internal/plan/jobs":           true,
	"internal/image/assemble -> internal/plan/sys":            true,
	"internal/image/kit -> internal/disk/usb":                 true,
	"internal/image/kit -> internal/plan/jobs":                true,
	"internal/image/kit/files -> internal/disk/usb/kitlayout": true,
	"internal/image/place -> internal/plan/fetch":             true,
	"internal/image/place -> internal/plan/jobs":              true,
	"internal/install/job -> internal/disk/bundle":            true,
	"internal/install/job -> internal/disk/priv":              true,
	"internal/install/job -> internal/disk/usb":               true,
	"internal/install/job -> internal/plan/detect":            true,
	"internal/install/job -> internal/plan/fetch":             true,
	"internal/install/job -> internal/plan/jobs":              true,
	"internal/install/job -> internal/plan/sys":               true,
	"internal/install/job -> internal/plan/trust":             true,
	"internal/install/target -> internal/disk/bundle":         true,
	"internal/install/target -> internal/disk/usb":            true,
	"internal/install/target -> internal/plan/detect":         true,
	"internal/install/target -> internal/plan/jobs":           true,
	"internal/install/target -> internal/plan/report":         true,
	"internal/install/target -> internal/plan/sys":            true,
	"internal/install/target -> internal/plan/trust":          true,
}

func TestPackageBoundaries(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	fset := token.NewFileSet()
	seenLegacy := map[string]bool{}
	var violations []string

	for _, walkRoot := range walkRoots {
		dir := filepath.Join(root, walkRoot)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if walkRoot == "ci" && d == nil {
					return nil
				}
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			relDir, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			srcPkg := filepath.ToSlash(relDir)
			srcDom := domainOf(srcPkg)

			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			for _, imp := range f.Imports {
				unquoted, err := strconv.Unquote(imp.Path.Value)
				if err != nil || !strings.HasPrefix(unquoted, modulePrefix) {
					continue
				}
				dstPkg := strings.TrimPrefix(unquoted, modulePrefix)
				dstDom := domainOf(dstPkg)
				if srcDom == dstDom {
					continue
				}
				if allowedDomain[srcDom][dstDom] {
					continue
				}
				// Test-only blank imports of internal/producers/register in plan packages are allowed
				// so package unit tests exercise registered producers without polluting production imports.
				if strings.HasSuffix(d.Name(), "_test.go") && dstPkg == "internal/producers/register" {
					continue
				}
				edge := srcPkg + " -> " + dstPkg
				if m1LegacyEdges[edge] {
					seenLegacy[edge] = true
					continue
				}
				relFile, _ := filepath.Rel(root, path)
				violations = append(violations, fmt.Sprintf("%s: forbidden cross-domain import %s", filepath.ToSlash(relFile), edge))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", walkRoot, err)
		}
	}

	sort.Strings(violations)
	for _, v := range violations {
		t.Error(v)
	}

	var stale []string
	for edge := range m1LegacyEdges {
		if !seenLegacy[edge] {
			stale = append(stale, edge)
		}
	}
	sort.Strings(stale)
	for _, edge := range stale {
		t.Errorf("stale legacy edge (remove from m1LegacyEdges): %s", edge)
	}
}

// producerPackages lists every producer package in the repository; none may import internal/plan/*.
var producerPackages = map[string]bool{
	"cryptex/conformance":                 true,
	"cryptex/rebuild/client":              true,
	"cryptex/seal":                        true,
	"cryptex/seal/cachefix":               true,
	"cryptex/swift":                       true,
	"internal/engine/codesig":             true,
	"internal/engine/make":                true,
	"internal/engine/patch":               true,
	"internal/image/aot":                  true,
	"internal/image/donors/apple27":       true,
	"internal/image/donors/compilerservice": true,
	"internal/image/donors/dsc":           true,
	"internal/image/donors/kcbuilder":     true,
	"internal/image/donors/kdk":           true,
	"internal/image/donors/livetext":      true,
	"internal/image/donors/metal27":       true,
	"internal/image/donors/oclp":          true,
	"internal/image/donors/tahoe":         true,
	"internal/image/icons":                true,
	"internal/image/runtime":              true,
	"internal/image/seeds":                true,
	"internal/image/step/controlcenter":   true,
	"internal/image/step/folders":         true,
	"internal/image/step/hardware":        true,
	"internal/image/step/identity":        true,
	"internal/image/step/kernel":          true,
	"internal/image/step/programs":        true,
	"internal/image/step/runtime":         true,
	"internal/install/efi":                true,
	"internal/install/efi/opencore":       true,
	"metal/shaders/metallib":              true,
	"metal/shaders/quad":                  true,
	"metal/shaders/repair":                true,
	"metal/shaders/requests":              true,
}

// TestThinCoreAndProducerBoundaries enforces the Steps 1-3 (A1, A2, A3) layer invariants with zero exceptions:
//  1. Every package under internal/core/ imports nothing outside internal/core/ (stdlib + core only).
//  2. No producer package imports any package under internal/plan/ or internal/disk/.
//  3. Every package under internal/disk/ imports only internal/core/ and internal/disk/ (zero plan/producers/screens).
//  4. Every package under internal/ui/ (screens) imports only internal/core/, internal/plan/, and internal/ui/.
func TestThinCoreAndProducerBoundaries(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	fset := token.NewFileSet()
	for _, walkRoot := range walkRoots {
		dir := filepath.Join(root, walkRoot)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			relDir, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			srcPkg := filepath.ToSlash(relDir)
			inCore := strings.HasPrefix(srcPkg, "internal/core/")
			inDisk := strings.HasPrefix(srcPkg, "internal/disk/")
			inUI := strings.HasPrefix(srcPkg, "internal/ui/")
			isProducer := producerPackages[srcPkg]
			if !inCore && !inDisk && !inUI && !isProducer {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			relFile, _ := filepath.Rel(root, path)
			for _, imp := range f.Imports {
				unquoted, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				if inCore {
					if strings.HasPrefix(unquoted, modulePrefix) {
						dst := strings.TrimPrefix(unquoted, modulePrefix)
						if !strings.HasPrefix(dst, "internal/core/") {
							t.Errorf("%s: thin core package %s imports non-core repo package %s", filepath.ToSlash(relFile), srcPkg, dst)
						}
					} else if strings.Contains(strings.Split(unquoted, "/")[0], ".") {
						t.Errorf("%s: thin core package %s imports third-party package %s", filepath.ToSlash(relFile), srcPkg, unquoted)
					}
				}
				if isProducer && (strings.HasPrefix(unquoted, modulePrefix+"internal/plan/") || strings.HasPrefix(unquoted, modulePrefix+"internal/disk/")) {
					dst := strings.TrimPrefix(unquoted, modulePrefix)
					t.Errorf("%s: producer package %s imports %s", filepath.ToSlash(relFile), srcPkg, dst)
				}
				if inDisk && strings.HasPrefix(unquoted, modulePrefix) {
					dst := strings.TrimPrefix(unquoted, modulePrefix)
					if !strings.HasPrefix(dst, "internal/core/") && !strings.HasPrefix(dst, "internal/disk/") {
						t.Errorf("%s: disk package %s imports non-core/disk package %s", filepath.ToSlash(relFile), srcPkg, dst)
					}
				}
				if inUI && strings.HasPrefix(unquoted, modulePrefix) {
					dst := strings.TrimPrefix(unquoted, modulePrefix)
					if !strings.HasPrefix(dst, "internal/core/") && !strings.HasPrefix(dst, "internal/plan/") && !strings.HasPrefix(dst, "internal/ui/") {
						t.Errorf("%s: screens package %s imports forbidden package %s", filepath.ToSlash(relFile), srcPkg, dst)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", walkRoot, err)
		}
	}
}

// producerFamily assigns each producer package to its isolated family (Standard B2).
var producerFamily = map[string]string{
	"cryptex/conformance":                   "cryptex",
	"cryptex/rebuild/client":                "cryptex",
	"cryptex/seal":                          "cryptex",
	"cryptex/seal/cachefix":                 "cryptex",
	"cryptex/swift":                         "cryptex",
	"internal/engine/codesig":               "edit",
	"internal/engine/make":                  "edit",
	"internal/engine/patch":                 "edit",
	"internal/image/aot":                    "runtime",
	"internal/image/donors/apple27":         "inputs",
	"internal/image/donors/compilerservice": "inputs",
	"internal/image/donors/dsc":             "inputs",
	"internal/image/donors/kcbuilder":       "inputs",
	"internal/image/donors/kdk":             "inputs",
	"internal/image/donors/livetext":        "inputs",
	"internal/image/donors/metal27":         "inputs",
	"internal/image/donors/oclp":            "inputs",
	"internal/image/donors/tahoe":           "inputs",
	"internal/image/icons":                  "caches",
	"internal/image/runtime":                "runtime",
	"internal/image/seeds":                  "caches",
	"internal/image/step/controlcenter":     "runtime",
	"internal/image/step/folders":           "runtime",
	"internal/image/step/hardware":          "inputs",
	"internal/image/step/identity":          "runtime",
	"internal/image/step/kernel":            "kernel",
	"internal/image/step/programs":          "runtime",
	"internal/image/step/runtime":           "runtime",
	"internal/install/efi":                  "efi",
	"internal/install/efi/opencore":         "efi",
	"metal/shaders/metallib":                "metal",
	"metal/shaders/quad":                    "metal",
	"metal/shaders/repair":                  "metal",
	"metal/shaders/requests":                "metal",
}

// transitionalEditEdges are the remaining producer->edit (patch/codesig) helper edges
// slated for retirement as edit helpers consolidate in Steps 3-6. Zero other cross-family
// producer imports are permitted anywhere in the repository.
var transitionalEditEdges = map[string]bool{
	"internal/image/aot -> internal/engine/codesig":                    true,
	"internal/image/donors/compilerservice -> internal/engine/codesig": true,
	"internal/image/donors/metal27 -> internal/engine/codesig":         true,
	"internal/image/donors/tahoe -> internal/engine/patch":             true,
	"internal/image/runtime -> internal/engine/codesig":                true,
	"internal/image/step/controlcenter -> internal/engine/codesig":     true,
	"internal/image/step/hardware -> internal/engine/patch":            true,
	"internal/image/step/identity -> internal/engine/codesig":          true,
	"internal/image/step/programs -> internal/engine/patch":            true,
	"internal/image/step/runtime -> internal/engine/codesig":           true,
}

// TestStep2ProducerIsolationAndPlanWiring enforces the Step 2 (B2) invariants:
//  1. Only cmd/* and *_test.go may import internal/producers/register.
//  2. Plan orchestrators (assemble, kit, install/job) never import producer packages
//     directly in non-test code (except the 2 transitional .haop patch-pack edges).
//  3. Producer families never import each other across families (except the narrow
//     transitionalEditEdges allowlist).
func TestStep2ProducerIsolationAndPlanWiring(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	planOrchestrators := map[string]bool{
		"internal/image/assemble": true,
		"internal/image/kit":      true,
		"internal/install/job":    true,
	}
	planTransitionalPack := map[string]bool{
		"internal/image/assemble -> internal/engine/patch": true,
		"internal/image/kit -> internal/engine/patch":      true,
	}

	fset := token.NewFileSet()
	seenTransitional := map[string]bool{}

	for _, walkRoot := range walkRoots {
		dir := filepath.Join(root, walkRoot)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			isTest := strings.HasSuffix(d.Name(), "_test.go")
			relDir, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			srcPkg := filepath.ToSlash(relDir)
			relFile, _ := filepath.Rel(root, path)

			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			for _, imp := range f.Imports {
				unquoted, err := strconv.Unquote(imp.Path.Value)
				if err != nil || !strings.HasPrefix(unquoted, modulePrefix) {
					continue
				}
				dstPkg := strings.TrimPrefix(unquoted, modulePrefix)

				// Rule 1: Only cmd/* and *_test.go may import internal/producers/register.
				if dstPkg == "internal/producers/register" && !isTest && !strings.HasPrefix(srcPkg, "cmd/") && srcPkg != "internal/producers/register" {
					t.Errorf("%s: non-cmd production package %s must not import internal/producers/register", filepath.ToSlash(relFile), srcPkg)
				}

				// Rule 2: Plan orchestrators must invoke producers through core/producer.Registry.
				if !isTest && planOrchestrators[srcPkg] && producerPackages[dstPkg] {
					edge := srcPkg + " -> " + dstPkg
					if !planTransitionalPack[edge] {
						t.Errorf("%s: plan orchestrator %s imports producer %s directly (use internal/core/producer.Registry)", filepath.ToSlash(relFile), srcPkg, dstPkg)
					}
				}

				// Rule 3: No cross-family producer imports.
				if srcFam, ok := producerFamily[srcPkg]; ok {
					if dstFam, ok := producerFamily[dstPkg]; ok && srcFam != dstFam {
						edge := srcPkg + " -> " + dstPkg
						if transitionalEditEdges[edge] {
							seenTransitional[edge] = true
						} else {
							t.Errorf("%s: cross-family producer import %s (%s -> %s)", filepath.ToSlash(relFile), edge, srcFam, dstFam)
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", walkRoot, err)
		}
	}

	for edge := range transitionalEditEdges {
		if !seenTransitional[edge] {
			t.Errorf("stale transitionalEditEdges entry (remove it): %s", edge)
		}
	}
}
