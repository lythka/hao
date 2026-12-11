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
	"cmd":              {"internal/ui": true, "internal/plan": true, "internal/disk": true, "internal/core": true, "internal/engine": true, "internal/image": true, "internal/install": true, "cryptex": true, "metal": true},
	"internal/ui":      {"internal/core": true, "internal/plan": true, "internal/engine": true, "internal/image": true, "internal/install": true, "cryptex": true, "metal": true},
	"internal/plan":    {"internal/core": true, "internal/disk": true},
	"internal/disk":    {"internal/core": true},
	"internal/image":   {"internal/core": true, "internal/engine": true, "cryptex": true, "metal": true},
	"internal/install": {"internal/core": true, "internal/engine": true},
	"internal/engine":  {"internal/core": true},
	"cryptex":          {"internal/core": true},
	"metal":            {"internal/core": true},
	"internal/core":    {},
	"ci":               {},
}

// walkRoots are the repository roots scanned for Go packages.
var walkRoots = []string{"cmd", "internal", "cryptex", "metal", "ci"}

// m1LegacyEdges records exact pre-existing cross-domain imports preserved verbatim
// during the monorepo consolidation. Adding any new cross-boundary edge fails this
// test; retiring a legacy edge requires deleting its entry here so boundaries ratchet
// strictly tighter over time.
var m1LegacyEdges = map[string]bool{
	"internal/plan/detect -> internal/engine/recipe":                       true,
	"internal/disk/priv -> internal/image/assemble":                        true,
	"internal/disk/priv -> internal/image/kit/files":                       true,
	"internal/disk/priv -> internal/install/usb":                           true,
	"internal/disk/priv -> internal/plan/jobs":                             true,
	"internal/disk/priv -> internal/plan/sys":                              true,
	"cryptex/seal -> internal/image/donors/tahoe":                          true,
	"cryptex/seal -> internal/image/step/identity":                         true,
	"cryptex/seal -> internal/image/step/programs":                         true,
	"cryptex/seal -> internal/image/step/runtime":                          true,
	"cryptex/seal -> internal/engine/codesig":                              true,
	"cryptex/seal -> internal/engine/patch":                                true,
	"metal/shaders/metallib -> internal/image/donors/apple27":              true,
	"metal/shaders/metallib -> internal/image/place":                       true,
	"metal/shaders/quad -> internal/image/donors/apple27":                  true,
	"metal/shaders/quad -> internal/image/place":                           true,
	"metal/shaders/quad -> internal/image/place/placetest":                 true,
	"metal/shaders/quad -> internal/engine/codesig":                        true,
	"metal/shaders/repair -> internal/image/place":                         true,
	"internal/image/assemble -> internal/install/efi/opencore":             true,
	"internal/image/kit -> internal/install/efi":                           true,
	"internal/image/kit/files -> internal/install/usb/kitlayout":           true,
	"internal/install/efi -> internal/image/donors/apple27":                true,
	"internal/install/efi/opencore -> internal/image/step/kernel":          true,
	"internal/install/efi/opencore -> internal/image/step/runtime":         true,
	"internal/install/job -> metal/shaders/metallib":                       true,
	"internal/install/job -> metal/shaders/quad":                           true,
	"internal/install/job -> metal/shaders/repair":                         true,
	"internal/install/job -> internal/image/assemble":                      true,
	"internal/install/job -> internal/image/donors/apple27":                true,
	"internal/install/job -> internal/image/donors/compilerservice":        true,
	"internal/install/job -> internal/image/donors/kcbuilder":              true,
	"internal/install/job -> internal/image/donors/kdk":                    true,
	"internal/install/job -> internal/image/donors/livetext":               true,
	"internal/install/job -> internal/image/donors/metal27":                true,
	"internal/install/job -> internal/image/donors/oclp":                   true,
	"internal/install/job -> internal/image/donors/tahoe":                  true,
	"internal/install/job -> internal/image/kit":                           true,
	"internal/install/job -> internal/image/place":                         true,
	"internal/install/job -> internal/image/runtime":                       true,
	"internal/install/target -> internal/image/assemble":                   true,
	"internal/install/target -> internal/image/kit/files":                  true,
	"internal/install/usb -> internal/image/kit":                           true,
	"internal/engine/recipe -> internal/image/donors/apple27":              true,
	"internal/engine/recipe -> internal/image/place":                       true,
	// Transitional A1->A3/A4 edges: packages slated to move into plan/ or disk/ in Steps 3-4,
	// plus the 5 producer vol imports replaced by core views in Steps 2-3.
	"cryptex/seal -> internal/disk/vol":                    true,
	"internal/engine/recipe -> internal/plan/jobs":         true,
	"internal/engine/schema3 -> internal/disk/vol":         true,
	"internal/image/assemble -> internal/disk/vol":         true,
	"internal/image/assemble -> internal/plan/detect":      true,
	"internal/image/assemble -> internal/plan/jobs":        true,
	"internal/image/assemble -> internal/plan/sys":         true,
	"internal/image/donors/tahoe -> internal/disk/vol":     true,
	"internal/image/kit -> internal/plan/jobs":             true,
	"internal/image/place -> internal/plan/fetch":          true,
	"internal/image/place -> internal/plan/jobs":           true,
	"internal/image/step/folders -> internal/disk/vol":     true,
	"internal/image/step/hardware -> internal/disk/vol":    true,
	"internal/image/step/runtime -> internal/disk/vol":     true,
	"internal/install/job -> internal/disk/bundle":         true,
	"internal/install/job -> internal/disk/priv":           true,
	"internal/install/job -> internal/plan/detect":         true,
	"internal/install/job -> internal/plan/fetch":          true,
	"internal/install/job -> internal/plan/jobs":           true,
	"internal/install/job -> internal/plan/sys":            true,
	"internal/install/job -> internal/plan/trust":          true,
	"internal/install/netboot/server -> internal/disk/bundle": true,
	"internal/install/target -> internal/disk/bundle":      true,
	"internal/install/target -> internal/plan/detect":      true,
	"internal/install/target -> internal/plan/jobs":        true,
	"internal/install/target -> internal/plan/report":      true,
	"internal/install/target -> internal/plan/sys":         true,
	"internal/install/target -> internal/plan/trust":       true,
	"internal/install/usb -> internal/plan/jobs":           true,
	"internal/install/usb -> internal/plan/sys":            true,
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

// TestThinCoreAndProducerBoundaries enforces the Step 1 (A1) invariants with zero exceptions:
//  1. Every package under internal/core/ imports nothing outside internal/core/ (stdlib + core only).
//  2. No producer package imports any package under internal/plan/.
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
			isProducer := producerPackages[srcPkg]
			if !inCore && !isProducer {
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
				if isProducer && strings.HasPrefix(unquoted, modulePrefix+"internal/plan/") {
					dst := strings.TrimPrefix(unquoted, modulePrefix)
					t.Errorf("%s: producer package %s imports plan package %s", filepath.ToSlash(relFile), srcPkg, dst)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", walkRoot, err)
		}
	}
}
