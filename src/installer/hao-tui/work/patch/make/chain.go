package make

import (
	"fmt"
	"sort"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// Several recipes change one file. Each patch names the exact input it was made for, so a chain is checked link by
// link when a release is made: the output of one is the input of the next, in the order the recipes are applied in.

// Walk is what following the recipes in one order found.
type Walk struct {
	Used     []int             // entries of the index the order needs
	Problems []string          // gaps: a recipe without the patch for the file as it is at its turn
	Final    map[string]string // path -> sha256 of the file after the last recipe; empty: made during the build
}

// Chain follows every path of INDEX through the recipes in ORDER, from the files BASE says are there before any recipe
// (path -> sha256; a path that is not in it has no file).
func Chain(index patch.Index, order []string, base map[string]string) Walk {
	w := Walk{Final: map[string]string{}}
	byPath := map[string]map[string][]int{}
	var paths []string
	for i, e := range index.Patches {
		if byPath[e.Path] == nil {
			byPath[e.Path] = map[string][]int{}
			paths = append(paths, e.Path)
		}
		byPath[e.Path][e.Recipe] = append(byPath[e.Path][e.Recipe], i)
	}
	sort.Strings(paths)
	for _, path := range paths {
		now, known := base[path], true
		for _, recipe := range order {
			entries := byPath[path][recipe]
			if len(entries) == 0 {
				continue
			}
			// One recipe may change a file more than once (its edits, then a step during the build): follow its own
			// links as long as one fits.
			took := 0
			for moved := true; moved; {
				moved = false
				for _, i := range entries {
					e := index.Patches[i]
					if !known && e.Kind != patch.KindLate {
						continue
					}
					if known && e.Input != now {
						continue
					}
					if !known && e.Input != "" {
						continue
					}
					w.Used = append(w.Used, i)
					took++
					now, known = e.Output.SHA256, e.Kind != patch.KindLate
					moved = known // a late patch ends what can be followed for this recipe
					break
				}
			}
			if took == 0 {
				var have []string
				for _, i := range entries {
					in := index.Patches[i].Input
					if in == "" {
						in = "no file"
					} else {
						in = in[:12]
					}
					have = append(have, in)
				}
				state := "no file there"
				switch {
				case !known:
					state = "a file made during the build, which only a late patch can follow"
				case now != "":
					state = "the file " + now[:12]
				}
				w.Problems = append(w.Problems, fmt.Sprintf("%s: %s has no patch for %s; it has patches for %v", path, recipe, state, have))
			}
		}
		if !known {
			now = ""
		}
		w.Final[path] = now
	}
	sort.Ints(w.Used)
	return w
}

// Unused lists the entries no walk used: variants a release would carry for nothing.
func Unused(index patch.Index, walks ...Walk) []int {
	used := map[int]bool{}
	for _, w := range walks {
		for _, i := range w.Used {
			used[i] = true
		}
	}
	var out []int
	for i := range index.Patches {
		if !used[i] {
			out = append(out, i)
		}
	}
	return out
}
