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

// allowedTLD defines the target dependency boundaries between top-level Go directories.
var allowedTLD = map[string]map[string]bool{
	"app":       {"core": true, "patcher": true, "image": true, "installer": true, "netboot": true, "cryptex": true, "gen": true},
	"image":     {"core": true, "patcher": true, "cryptex": true, "gen": true},
	"installer": {"core": true, "patcher": true},
	"netboot":   {"core": true},
	"patcher":   {"core": true},
	"cryptex":   {"core": true},
	"gen":       {"core": true},
	"core":      {},
	"ci":        {},
}

// m1LegacyEdges records exact pre-existing cross-TLD imports preserved verbatim
// during the Milestone 1 mechanical Go lift. Adding any new cross-boundary edge
// fails this test; retiring a legacy edge in Milestone 2+ requires deleting its
// entry here so boundaries ratchet strictly tighter over time.
var m1LegacyEdges = map[string]bool{
	"core/detect -> patcher/recipe":             true,
	"core/priv -> image/assemble":               true,
	"core/priv -> image/kit/files":              true,
	"core/priv -> installer/usb":                true,
	"core/priv -> patcher/overlay":              true,
	"cryptex/seal -> image/donors/tahoe":        true,
	"cryptex/seal -> image/step/identity":       true,
	"cryptex/seal -> image/step/programs":       true,
	"cryptex/seal -> image/step/runtime":        true,
	"cryptex/seal -> patcher/codesig":           true,
	"cryptex/seal -> patcher/patch":             true,
	"gen/aot -> patcher/codesig":                true,
	"gen/shaders/metallib -> image/donors/apple27": true,
	"gen/shaders/metallib -> image/place":       true,
	"gen/shaders/quad -> image/donors/apple27":  true,
	"gen/shaders/quad -> image/place":           true,
	"gen/shaders/quad -> image/place/placetest": true,
	"gen/shaders/quad -> patcher/codesig":       true,
	"gen/shaders/repair -> image/place":         true,
	"image/assemble -> installer/efi/opencore":  true,
	"image/kit -> installer/efi":                true,
	"image/kit/files -> installer/usb/kitlayout": true,
	"installer/efi -> image/donors/apple27":     true,
	"installer/efi/opencore -> image/step/kernel":  true,
	"installer/efi/opencore -> image/step/runtime": true,
	"installer/job -> gen/shaders/metallib":     true,
	"installer/job -> gen/shaders/quad":         true,
	"installer/job -> gen/shaders/repair":       true,
	"installer/job -> image/assemble":           true,
	"installer/job -> image/donors/apple27":     true,
	"installer/job -> image/donors/compilerservice": true,
	"installer/job -> image/donors/kcbuilder":   true,
	"installer/job -> image/donors/kdk":         true,
	"installer/job -> image/donors/livetext":    true,
	"installer/job -> image/donors/metal27":     true,
	"installer/job -> image/donors/oclp":        true,
	"installer/job -> image/donors/tahoe":       true,
	"installer/job -> image/kit":                true,
	"installer/job -> image/place":              true,
	"installer/job -> image/runtime":            true,
	"installer/target -> image/assemble":        true,
	"installer/target -> image/kit/files":       true,
	"installer/usb -> image/kit":                true,
	"patcher/overlay -> image/assemble":         true,
	"patcher/recipe -> image/donors/apple27":    true,
	"patcher/recipe -> image/place":             true,
}

func TestPackageBoundaries(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	fset := token.NewFileSet()
	seenLegacy := map[string]bool{}
	var violations []string

	for tld := range allowedTLD {
		dir := filepath.Join(root, tld)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if tld == "ci" && d == nil {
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
			srcTLD := strings.SplitN(srcPkg, "/", 2)[0]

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
				dstTLD := strings.SplitN(dstPkg, "/", 2)[0]
				if srcTLD == dstTLD {
					continue
				}
				if allowedTLD[srcTLD][dstTLD] {
					continue
				}
				edge := srcPkg + " -> " + dstPkg
				if m1LegacyEdges[edge] {
					seenLegacy[edge] = true
					continue
				}
				relFile, _ := filepath.Rel(root, path)
				violations = append(violations, fmt.Sprintf("%s: forbidden cross-TLD import %s", filepath.ToSlash(relFile), edge))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", tld, err)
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
		t.Errorf("stale m1LegacyEdges entry (remove it!): %s", edge)
	}
}
