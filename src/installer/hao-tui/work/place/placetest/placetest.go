// Package placetest makes small hao trees for the tests of the steps that make or complete rows.
package placetest

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// Tree writes in TOP a hao tree with one assembly, "test", whose macOS 27 build has the folder rows ROWS: each at its
// path below TOP, pinned to WANT, the folder as it must be when it is whole. It opens the tree.
func Tree(t testing.TB, top string, rows map[string]Row) *place.Tree {
	t.Helper()
	inputs := filepath.Join(top, "pipeline", "inputs")
	for _, d := range []string{"golden/g", "d", "common"} {
		if err := os.MkdirAll(filepath.Join(inputs, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"pipeline/assemblies/test.json": `{"golden_build": "g", "donor_build": "d"}`,
		"pipeline/release-classes.json": `{"rows": {}}`,
	}
	for name, r := range rows {
		sum, err := place.Row{}.Hash(context.Background(), r.Want, nil)
		if err != nil {
			t.Fatal(err)
		}
		files["pipeline/inputs/golden/g/"+name] = sum + " " + r.Path + "\n"
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(top, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := place.OpenTree(top, "test")
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// Row is a folder row: where it is in the tree, and a folder that is what it must be.
type Row struct{ Path, Want string }
