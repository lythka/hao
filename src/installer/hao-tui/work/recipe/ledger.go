package recipe

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The layers that install files before any recipe runs: a "files" entry with one of them names a base, not a write.
var beforeRecipes = []string{"golden-system", "golden-finalize", "boot-and-esp", "hardware"}

// Writer is one recipe's write of a declared path: the whole file ("origin") or an edit spec ("edits").
type Writer struct {
	Recipe string
	Action string // "origin" or "edits"

	// an origin
	Origin *pyjson.Object
	Tree   bool
	Unpack bool
	// an edit spec
	Spec       string   // the spec's file in the recipe's folder (first when split across Format 2 files)
	Specs      []string // all spec files for this entry in order
	Edits      []string // its edits' ids
	Sign       bool
	OriginKind string // whose bytes the spec says it edits

	// the declaration's other keys, as they are written
	Install, Source, Input, After, Content, Reason, Exclude any
}

func (w Writer) specList() []string {
	if len(w.Specs) > 0 {
		return w.Specs
	}
	if w.Spec != "" {
		return []string{w.Spec}
	}
	return nil
}

func (w Writer) json() map[string]any {
	out := map[string]any{"recipe": w.Recipe, "action": w.Action, "install": w.Install, "source": w.Source, "after": w.After,
		"content": w.Content, "reason": w.Reason}
	if w.Action == "edits" {
		maps.Copy(out, map[string]any{"spec": w.Spec, "edits": w.Edits, "sign": w.Sign, "origin_kind": w.OriginKind, "input": w.Input})
	} else {
		maps.Copy(out, map[string]any{"origin": w.Origin, "tree": w.Tree, "unpack": w.Unpack, "exclude": w.Exclude})
	}
	return out
}

// Base is the layer that supplies a path before any recipe: Golden Gate ("apple"), a Tahoe donor root ("tahoe") or OCLP
// ("oclp"), and the recipe that answers for it when one declares it.
type Base struct{ Kind, Detail, Recipe string }

// OwnTree says that a path is inside a tree its first writer installs whole: that recipe wrote it first.
type OwnTree struct {
	Tree, Recipe     string
	Row, Source      any
	Unpack           bool
	Install, Exclude any
}

// Entry is one declared path: its base and every write of it, in set order.
type Entry struct {
	Path       string
	Base       Base
	Writers    []Writer
	Problems   []string // always refused
	Chain      string   // the kinds of several writers on one path, joined by commas; refused unless it is expected
	OwnTree    *OwnTree
	InsideTree *struct{ Tree, Recipe string }
	Signs      int
}

// Ledger is every path the recipes of a plan declare.
type Ledger struct {
	Paths   []string // in the order they were first declared
	Entries map[string]*Entry
}

// JSON is the ledger as pipeline/ledger.py holds it, for a comparison.
func (l *Ledger) JSON() map[string]any {
	out := map[string]any{}
	for p, e := range l.Entries {
		base := map[string]any{"kind": e.Base.Kind, "detail": e.Base.Detail}
		if e.Base.Recipe != "" {
			base["recipe"] = e.Base.Recipe
		}
		writers := []any{}
		for _, w := range e.Writers {
			writers = append(writers, w.json())
		}
		x := map[string]any{"path": e.Path, "base": base, "writers": writers, "problems": append([]string{}, e.Problems...), "chain": nil,
			"signs": e.Signs}
		if e.Chain != "" {
			x["chain"] = e.Chain
		}
		if o := e.OwnTree; o != nil {
			own := map[string]any{"tree": o.Tree, "recipe": o.Recipe, "row": o.Row, "source": o.Source}
			if o.Unpack {
				maps.Copy(own, map[string]any{"unpack": true, "install": o.Install, "exclude": o.Exclude})
			}
			x["own_tree"] = own
		}
		if e.InsideTree != nil {
			x["inside_tree"] = map[string]any{"tree": e.InsideTree.Tree, "recipe": e.InsideTree.Recipe}
		}
		out[p] = x
	}
	return out
}

// layer is one file or folder OCLP's hardware overlay installs for a target.
type oclpEntry struct{ dest, op, patchset string }

// layers are the target's OCLP entries and the Tahoe donor roots.
func (t *Tree) layers(target string) ([]oclpEntry, []string, error) {
	var oclp []oclpEntry
	if profile := t.oclpProfile(target); isFile(profile) {
		p, err := readObject(profile)
		if err != nil {
			return nil, nil, err
		}
		for _, e := range list(get(p, "entries")) {
			for _, k := range []string{"destination", "operation", "patch"} {
				if _, ok := get(e, k).(string); !ok {
					return nil, nil, fmt.Errorf("%s: an entry has no %s", t.rel(profile), k)
				}
			}
			oclp = append(oclp, oclpEntry{strings.TrimLeft(str(get(e, "destination")), "/"), str(get(e, "operation")), str(get(e, "patch"))})
		}
	}
	donors, err := readObject(t.path("src", "host-tools", "tahoe-donors", "recipes", "intel-donors.json"))
	if err != nil {
		return nil, nil, err
	}
	return oclp, append(strs(get(donors, "system_roots")), strs(get(donors, "extensions_roots"))...), nil
}

// baseOf is the layer that supplies PATH before any recipe.
func baseOf(path string, oclp []oclpEntry, tahoe []string) Base {
	if under(path, "EFI") || under(path, "<ESP>") { // "<ESP>/...": the EFI partition outside its EFI folder
		return Base{Kind: "oclp", Detail: "EFI partition (OpenCore)"}
	}
	var hit *Base
	for _, e := range oclp { // later patch sets win, as OCLP applies them in order
		if !under(path, e.dest) {
			continue
		}
		how := "merge of " + e.dest
		if e.op == "Overwrite System Volume" && path == e.dest {
			how = "overwrite"
		} else if strings.HasPrefix(e.op, "Overwrite") {
			how = "overwrite of " + e.dest
		}
		hit = &Base{Kind: "oclp", Detail: e.patchset + " (" + how + ")"}
	}
	if hit != nil {
		return *hit
	}
	if slices.ContainsFunc(tahoe, func(r string) bool { return under(path, r) }) {
		return Base{Kind: "tahoe", Detail: "Tahoe donor root"}
	}
	return Base{Kind: "apple", Detail: "Golden Gate"}
}

// Ledger is every path the recipes SETFILE applies on TARGET for BUILD declare (Plan's arguments), each with its base and
// its writers in set order, and with the chains Lint refuses.
func (t *Tree) Ledger(ctx context.Context, setfile, target, build string) (*Ledger, error) {
	l, err := t.ledger(ctx, setfile, target, build)
	if err != nil {
		return nil, refuse("the files this set declares could not be listed", err)
	}
	return l, nil
}

func (t *Tree) ledger(ctx context.Context, setfile, target, build string) (*Ledger, error) {
	oclp, tahoe, err := t.layers(target)
	if err != nil {
		return nil, err
	}
	plan, err := t.plan(ctx, setfile, target, build, PlanOptions{})
	if err != nil {
		return nil, err
	}
	type layered struct {
		path string
		tree bool
		name string
	}
	var answered []layered
	recipes := map[string]*pyjson.Object{}
	for _, name := range plan.Names() {
		p, err := t.Recipe(name)
		if err != nil {
			return nil, err
		}
		recipes[name] = p
		for _, f := range list(get(p, "files")) {
			if layer, ok := get(f, "layer").(string); ok && slices.Contains(beforeRecipes, layer) {
				answered = append(answered, layered{str(get(f, "path")), truthy(get(f, "tree")), name})
			}
		}
	}
	l := &Ledger{Entries: map[string]*Entry{}}
	for _, name := range plan.Names() {
		for _, f := range list(get(recipes[name], "files")) {
			if truthy(get(f, "layer")) { // a layer before the recipes installs it: a base, not a write
				continue
			}
			path, ok := get(f, "path").(string)
			if !ok {
				return nil, fmt.Errorf("%s: a files entry has no path", name)
			}
			e := l.Entries[path]
			if e == nil {
				e = &Entry{Path: path, Base: baseOf(path, oclp, tahoe)}
				l.Entries[path] = e
				l.Paths = append(l.Paths, path)
				for _, a := range answered {
					if path == a.path || a.tree && under(path, a.path) {
						e.Base.Recipe = a.name
						break
					}
				}
			}
			w := Writer{Recipe: name, Install: get(f, "install"), Source: get(f, "source"), After: get(f, "after"),
				Content: get(f, "content"), Reason: get(f, "reason")}
			if has(f, "edits") || has(f, "changes") {
				if has(f, "edits") && has(f, "changes") {
					return nil, fmt.Errorf("%s: %s declares both edits and changes", name, path)
				}
				var specFiles []string
				if has(f, "edits") {
					if s, ok := get(f, "edits").(string); ok && s != "" {
						specFiles = []string{s}
					}
				} else {
					switch v := get(f, "changes").(type) {
					case string:
						if v != "" {
							specFiles = []string{v}
						}
					case []any:
						for _, x := range v {
							if s, ok := x.(string); ok && s != "" {
								specFiles = append(specFiles, s)
							}
						}
					}
				}
				if len(specFiles) == 0 {
					return nil, fmt.Errorf("%s: %s has no valid edits/changes path", name, path)
				}
				w.Action, w.Spec, w.Specs, w.Edits, w.Input = "edits", specFiles[0], specFiles, []string{}, get(f, "input")
				for _, file := range specFiles {
					spec, err := readObject(filepath.Join(t.Patches, name, file))
					if err != nil {
						return nil, err
					}
					if truthy(get(spec, "sign")) {
						w.Sign = true
					}
					prevLen := len(w.Edits)
					for _, x := range list(get(spec, "edits")) {
						w.Edits = append(w.Edits, str(get(x, "id")))
					}
					if len(w.Edits) == prevLen && str(get(spec, "kind")) == "late" {
						if ln := str(get(get(spec, "late"), "name")); ln != "" {
							w.Edits = append(w.Edits, ln)
						}
					}
					kind, ok := get(get(spec, "origin"), "kind").(string)
					if !ok {
						return nil, fmt.Errorf("%s: %s names no origin kind", name, file)
					}
					if w.OriginKind == "" {
						w.OriginKind = kind
					}
				}
			} else {
				origin, ok := get(f, "origin").(*pyjson.Object)
				if !ok {
					return nil, fmt.Errorf("%s: %s has neither an origin nor edits", name, path)
				}
				w.Action, w.Origin, w.Tree, w.Unpack, w.Exclude = "origin", origin, truthy(get(f, "tree")), truthy(get(f, "unpack")), get(f, "exclude")
			}
			e.Writers = append(e.Writers, w)
		}
	}
	var trees []treeWriter
	for _, p := range l.Paths {
		for _, w := range l.Entries[p].Writers {
			if w.Tree {
				trees = append(trees, treeWriter{p, w})
			}
		}
	}
	for _, p := range l.Paths {
		e := l.Entries[p]
		first := e.Writers[0].Recipe // a recipe editing a file of its own tree edits the tree's file
		var own *treeWriter
		for i, tw := range trees {
			if tw.w.Recipe == first && p != tw.path && under(p, tw.path) {
				own = &trees[i]
				break
			}
		}
		classify(e, own)
	}
	for _, p := range l.Paths { // another recipe's file inside a recipe's whole tree
		e := l.Entries[p]
		for _, tw := range trees {
			if p != tw.path && under(p, tw.path) && slices.ContainsFunc(e.Writers, func(w Writer) bool { return w.Recipe != tw.w.Recipe }) {
				e.InsideTree = &struct{ Tree, Recipe string }{tw.path, tw.w.Recipe}
				kinds := []string{"inside-tree"}
				for _, k := range strings.Split(e.Chain, ",") {
					if k != "" && !slices.Contains(kinds, k) {
						kinds = append(kinds, k)
					}
				}
				slices.Sort(kinds)
				e.Chain = strings.Join(kinds, ",")
			}
		}
	}
	return l, nil
}

// treeWriter is a recipe's declaration of a whole folder.
type treeWriter struct {
	path string
	w    Writer
}

// classify sets e.Chain (the kinds of its several writers) and e.Problems. OWN: the tree of its first writer the file is in.
func classify(e *Entry, own *treeWriter) {
	var kinds []string
	current := ""              // the recipe that last wrote the whole file or edited it
	currentKind := e.Base.Kind // what the file is, for an edit spec's origin
	if own != nil {
		e.OwnTree = &OwnTree{Tree: own.path, Recipe: own.w.Recipe, Row: get(own.w.Origin, "row"), Source: own.w.Source}
		if own.w.Unpack { // an archive the recipe unpacks: its member, as tar -x leaves it
			e.OwnTree.Unpack, e.OwnTree.Install, e.OwnTree.Exclude = true, own.w.Install, own.w.Exclude
		}
		current, currentKind = own.w.Recipe, "hao"
	}
	for i, w := range e.Writers {
		if w.Action == "edits" {
			inputRow := truthy(w.Input) && truthy(get(w.Input, "row"))
			switch {
			case current != "" && current != w.Recipe:
				kinds = append(kinds, "chain")
				if w.OriginKind != currentKind && w.OriginKind != "hao" {
					e.Problems = append(e.Problems, fmt.Sprintf("%s: spec origin %s, but the file is %s from %s", w.Recipe, w.OriginKind, currentKind, current))
				}
			case current == "" && inputRow:
				if kind := get(w.Input, "kind"); kind != w.OriginKind {
					e.Problems = append(e.Problems, fmt.Sprintf("%s: spec origin %s, but its input row is %s", w.Recipe, w.OriginKind, pyStr(kind)))
				}
				if e.Base.Kind == "oclp" { // our file in place of one OCLP installs
					kinds = append(kinds, "superseded")
				}
			case current == "" && w.OriginKind != currentKind && !(w.OriginKind == "hao" && currentKind == "apple"):
				e.Problems = append(e.Problems, fmt.Sprintf("%s: spec origin %s, but %s comes from %s (%s)", w.Recipe, w.OriginKind, e.Path, currentKind, e.Base.Detail))
			}
			current = w.Recipe
			continue
		}
		if current != "" && current != w.Recipe {
			// as Python finds the writer: the first one that is equal to it
			at := slices.IndexFunc(e.Writers, func(x Writer) bool { return reflect.DeepEqual(x, w) })
			if at < 0 {
				at = i
			}
			kind := "two-origins"
			if slices.ContainsFunc(e.Writers[:at], func(x Writer) bool { return x.Action == "edits" && x.Recipe != w.Recipe }) {
				kind = "dead-edits"
			}
			kinds = append(kinds, kind)
		} else if current == "" && e.Base.Kind == "oclp" && strings.HasSuffix(e.Base.Detail, "(overwrite)") {
			kinds = append(kinds, "superseded")
		}
		current, currentKind = w.Recipe, "hao"
	}
	for _, w := range e.Writers {
		if w.Action == "edits" && w.Sign {
			e.Signs++
		}
	}
	slices.Sort(kinds)
	e.Chain = strings.Join(slices.Compact(kinds), ",")
}

// writerNames is an entry's chain as the expected list writes it: the base, the tree it is inside, the writers.
func writerNames(e *Entry) []string {
	out := []string{e.Base.Kind}
	if e.InsideTree != nil {
		out = append(out, fmt.Sprintf("%s (tree %s)", e.InsideTree.Recipe, e.InsideTree.Tree))
	}
	for _, w := range e.Writers {
		out = append(out, w.Recipe)
	}
	return out
}

// Expected is one chain of pipeline/ledger-expected.json.
type Expected struct {
	Chain   any
	Writers []string
	raw     *pyjson.Object
}

// ExpectedChains reads pipeline/ledger-expected.json: for a path or a pattern, the chains that are expected on it.
func (t *Tree) ExpectedChains() (paths []string, chains map[string][]Expected, err error) {
	file := t.path("pipeline", "ledger-expected.json")
	chains = map[string][]Expected{}
	if !isFile(file) {
		return nil, chains, nil
	}
	data, err := readObject(file)
	if err != nil {
		return nil, nil, err
	}
	chainsObj, _ := get(data, "chains").(*pyjson.Object)
	for key, value := range chainsObj.All() {
		paths = append(paths, key)
		for _, w := range list(value) {
			o, _ := w.(*pyjson.Object)
			chains[key] = append(chains[key], Expected{Chain: get(o, "chain"), Writers: strs(get(o, "writers")), raw: o})
		}
	}
	return paths, chains, nil
}

// fnmatch is Python's fnmatch.fnmatchcase: "*" is any text (a "/" too), "?" one character, "[...]" one of a set.
func fnmatch(name, pattern string) bool {
	var b strings.Builder
	b.WriteString(`(?s)\A`)
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(pattern) && pattern[j] == '!' {
				j++
			}
			if j < len(pattern) && pattern[j] == ']' {
				j++
			}
			for j < len(pattern) && pattern[j] != ']' {
				j++
			}
			if j >= len(pattern) {
				b.WriteString(`\[`)
				continue
			}
			set := strings.ReplaceAll(pattern[i+1:j], `\`, `\\`)
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			} else if strings.HasPrefix(set, "^") {
				set = `\` + set
			}
			b.WriteString("[" + set + "]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`\z`)
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(name)
}

// expectedEntry is the chain of WANTS that E's chain is. A bench set's chain may end in writers of opt-in packs (DEV): it
// is then an expected chain plus those.
func expectedEntry(e *Entry, wants []Expected, dev []string) *Expected {
	names := writerNames(e)
	for {
		for i, want := range wants {
			chain, isText := want.Chain.(string)
			if want.raw.Len() == 2 && want.raw.Has("chain") && want.raw.Has("writers") && isText && chain == e.Chain &&
				len(list(get(want.raw, "writers"))) == len(want.Writers) && slices.Equal(want.Writers, names) {
				return &wants[i]
			}
		}
		if len(names) == 0 || !slices.Contains(dev, names[len(names)-1]) {
			return nil
		}
		names = names[:len(names)-1]
	}
}

// Lint is what ledger.py refuses in L: each entry's own problems, a chain that pipeline/ledger-expected.json does not list
// with the same writers, and a listed chain of recipes this set all applies that is a chain no longer.
func (t *Tree) Lint(l *Ledger) ([]string, error) {
	order, expected, err := t.ExpectedChains()
	if err != nil {
		return nil, err
	}
	packs, err := t.Packs()
	if err != nil {
		return nil, err
	}
	var dev []string // recipes of opt-in packs: bench images only
	for _, p := range packs {
		if p.OptIn() {
			dev = append(dev, p.Recipes...)
		}
	}
	entriesFor := func(path string) (out []Expected) {
		for _, p := range order {
			if p == path || strings.Contains(p, "*") && fnmatch(path, p) {
				out = append(out, expected[p]...)
			}
		}
		return out
	}
	bad := []string{}
	applied := map[string]bool{}
	var chained []string
	for _, path := range slices.Sorted(maps.Keys(l.Entries)) {
		e := l.Entries[path]
		for _, w := range e.Writers {
			applied[w.Recipe] = true
		}
		for _, p := range e.Problems {
			bad = append(bad, path+": "+p)
		}
		if e.Chain == "" {
			continue
		}
		chained = append(chained, path)
		wants := entriesFor(path)
		if expectedEntry(e, wants, dev) == nil {
			note := ""
			if len(wants) > 0 {
				raw := []any{}
				for _, w := range wants {
					raw = append(raw, w.raw)
				}
				note = " (expected " + string(pyjson.Dumps(raw, -1, false)) + ")"
			}
			bad = append(bad, fmt.Sprintf("%s: %s by %s is not in ledger-expected.json%s", path, e.Chain, strings.Join(writerNames(e), " -> "), note))
		}
	}
	for _, path := range slices.Sorted(slices.Values(order)) {
		for _, want := range expected[path] {
			all := true
			for _, w := range want.Writers[min(1, len(want.Writers)):] { // not the base layer; a tree owner by its name
				name, _, _ := strings.Cut(w, " (tree ")
				all = all && applied[name]
			}
			if all && !slices.ContainsFunc(chained, func(p string) bool { return p == path || fnmatch(p, path) }) {
				bad = append(bad, path+": listed in ledger-expected.json but no longer a chain: remove it")
			}
		}
	}
	return bad, nil
}

// recipes are the recipes that write a path of L.
func (l *Ledger) recipes() []string {
	var out []string
	for _, e := range l.Entries {
		for _, w := range e.Writers {
			if !slices.Contains(out, w.Recipe) {
				out = append(out, w.Recipe)
			}
		}
	}
	slices.Sort(out)
	return out
}
