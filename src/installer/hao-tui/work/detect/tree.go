package detect

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// Tree is a hao tree's data on Macs: the reviewed targets, OCLP's recorded profiles and model table, the device rules, the
// packs, the image profiles and the assemblies.
type Tree struct {
	Top      string
	Composed string // where composed targets are written: $HAO_COMPOSED, else Top/pipeline/composed
	EUID     int    // whose files count as one's own when a folder is checked
	rec      *recipe.Tree
}

const (
	generic = "generic"
	blank   = "blank" // the OS layer alone: the base of a composed target without a hardware overlay
)

// Open is the tree at TOP.
func Open(top string) (*Tree, error) {
	rec, err := recipe.Open(top)
	if err != nil {
		return nil, err
	}
	t := &Tree{Top: rec.Top, Composed: os.Getenv("HAO_COMPOSED"), EUID: os.Geteuid(), rec: rec}
	if t.Composed == "" {
		t.Composed = t.path("pipeline", "composed")
	}
	return t, nil
}

func (t *Tree) path(parts ...string) string {
	return filepath.Join(append([]string{t.Top}, parts...)...)
}

func (t *Tree) targets() string    { return t.path("pipeline", "targets") }
func (t *Tree) recorded() string   { return t.path("src", "host-tools", "oclp-hardware", "profiles") }
func (t *Tree) images() string     { return t.path("pipeline", "profiles") }
func (t *Tree) assemblies() string { return t.path("pipeline", "assemblies") }

// named is every NAME.json of FOLDER, by name, as Python's sorted glob gives them.
func named(folder string) []string {
	var out []string
	all, _ := os.ReadDir(folder)
	for _, e := range all {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i]+".json" < out[j]+".json" })
	return out
}

// forModel is the first file of FOLDER whose "model" is MODEL and that KEEP accepts: its name and content.
func forModel(folder, model string, keep func(pyjson.Object) bool) (string, pyjson.Object, error) {
	for _, n := range named(folder) {
		d, err := readObject(filepath.Join(folder, n+".json"))
		if err != nil {
			return "", nil, err
		}
		if m, ok := get(d, "model").(string); ok && m == model && (keep == nil || keep(d)) {
			return n, d, nil
		}
	}
	return "", nil, nil
}

// target is pipeline/targets/NAME.json, or nil when there is none that reads.
func (t *Tree) target(name string) pyjson.Object {
	if name == "" {
		return nil
	}
	d, _ := readObject(filepath.Join(t.targets(), name+".json"))
	return d
}

func (t *Tree) genericTarget(name string) bool { return truthy(get(t.target(name), "generic")) }

// pack is the pack NAME, or false.
func (t *Tree) pack(name string) (recipe.Pack, bool) {
	packs, _ := t.rec.Packs()
	for _, p := range packs {
		if p.Name == name {
			return p, true
		}
	}
	return recipe.Pack{}, false
}

// provenOn reports that the pack NAME is proven on MODEL.
func (t *Tree) provenOn(name, model string) bool {
	p, _ := t.pack(name)
	for _, m := range strs(get(p.Def, "proven_on")) {
		if m == model {
			return true
		}
	}
	return false
}
