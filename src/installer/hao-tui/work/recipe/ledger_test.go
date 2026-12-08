package recipe

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func editSpec(path, kind string, sign bool) map[string]any {
	s := map[string]any{"format": 1, "path": path, "origin": map[string]any{"kind": kind},
		"edits": []any{map[string]any{"id": "e", "kind": "literal", "at": 0, "find": "01", "replace": "00", "reason": "x"}}, "sign": nil}
	if sign {
		s["sign"] = map[string]any{"mode": "adhoc"}
	}
	return s
}

// files declares a recipe with FILES and its edit specs (name in edits/: spec).
func (f *fixture) files(name string, files []any, specs map[string]any, more ...map[string]any) {
	p := map[string]any{"stage": "oclp-hook", "files": files}
	for _, m := range more {
		for k, v := range m {
			p[k] = v
		}
	}
	for file, spec := range specs {
		f.json("patches/"+name+"/edits/"+file, spec)
	}
	f.recipe(name, p)
}

func (f *fixture) ledger(set ...string) *Ledger {
	f.t.Helper()
	l, err := f.tree.Ledger(context.Background(), f.write("set.txt", strings.Join(set, "\n")+"\n"), f.path("pipeline/targets/m.json"), "25G342")
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) lint(l *Ledger, expected map[string]any) []string {
	f.t.Helper()
	f.json("pipeline/ledger-expected.json", map[string]any{"chains": expected})
	bad, err := f.tree.Lint(l)
	if err != nil {
		f.t.Fatal(err)
	}
	return bad
}

func chainOf(chain string, writers ...string) []any {
	return []any{map[string]any{"chain": chain, "writers": writers}}
}

var (
	metalEdit = []any{map[string]any{"path": metal, "edits": "edits/m.json"}}
	metalSpec = map[string]any{"m.json": editSpec(metal, "oclp", true)}
)

func hao(path string, more ...string) map[string]any {
	d := map[string]any{"path": path, "origin": map[string]any{"kind": "hao"}}
	for _, k := range more {
		d[k] = true
	}
	return d
}

func TestBases(t *testing.T) {
	f := newFixture(t)
	oclp, tahoe, err := f.tree.layers(f.path("pipeline/targets/m.json"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]Base{
		metal:                                {"oclp", "Metal 3802 Common (merge of " + metalFramework + ")", ""},
		overwritten:                          {"oclp", "Metal 3802 .metallibs Tahoe (overwrite)", ""},
		"System/Library/Extensions/A.kext/A": {"tahoe", "Tahoe donor root", ""},
		"usr/lib/libz.dylib":                 {"apple", "Golden Gate", ""},
		"EFI/OC/config.plist":                {"oclp", "EFI partition (OpenCore)", ""},
		"<ESP>/boot":                         {"oclp", "EFI partition (OpenCore)", ""},
	} {
		if got := baseOf(path, oclp, tahoe); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

func TestSingleWritersAreClean(t *testing.T) {
	f := newFixture(t)
	f.files("a", metalEdit, metalSpec)
	f.files("b", []any{hao("usr/lib/new.dylib")}, nil)
	l := f.ledger("a", "b")
	if l.Entries[metal].Chain != "" || l.Entries["usr/lib/new.dylib"].Chain != "" || !reflect.DeepEqual(l.Paths, []string{metal, "usr/lib/new.dylib"}) {
		t.Errorf("%+v", l)
	}
	if bad := f.lint(l, nil); len(bad) != 0 {
		t.Errorf("%v", bad)
	}
}

func TestAChainIsRefusedUnlessItIsExpected(t *testing.T) {
	f := newFixture(t)
	f.files("a", metalEdit, metalSpec)
	f.files("b", metalEdit, metalSpec)
	f.pack("dev", map[string]any{"detect": map[string]any{"any_intel": true}, "opt_in": true})
	f.files("d", metalEdit, metalSpec, map[string]any{"pack": "dev"})
	l := f.ledger("a", "b")
	if e := l.Entries[metal]; e.Chain != "chain" || e.Signs != 2 {
		t.Fatalf("%+v", e)
	}
	want := []string{metal + ": chain by oclp -> a -> b is not in ledger-expected.json"}
	if bad := f.lint(l, nil); !reflect.DeepEqual(bad, want) {
		t.Errorf("%q", bad)
	}
	want = []string{metal + `: chain by oclp -> a -> b is not in ledger-expected.json (expected [{"chain": "chain", "writers": ["oclp", "a"]}])`}
	if bad := f.lint(l, map[string]any{metal: chainOf("chain", "oclp", "a")}); !reflect.DeepEqual(bad, want) {
		t.Errorf("%q", bad)
	}
	if bad := f.lint(l, map[string]any{metal: chainOf("chain", "oclp", "a", "b")}); len(bad) != 0 {
		t.Errorf("%q", bad)
	}
	// a writer of an opt-in pack may only extend an expected chain at its end
	bench := f.ledger("a", "b", "d")
	if bad := f.lint(bench, map[string]any{metal: chainOf("chain", "oclp", "a", "b")}); len(bad) != 0 {
		t.Errorf("%q", bad)
	}
	if bad := f.lint(f.ledger("a", "d", "b"), map[string]any{metal: chainOf("chain", "oclp", "a", "b")}); len(bad) != 1 {
		t.Errorf("%q", bad)
	}
}

func TestChainKinds(t *testing.T) {
	f := newFixture(t)
	f.files("a", []any{hao("usr/lib/x"), hao("usr/lib/hao", "tree")}, nil)
	f.files("b", []any{hao("usr/lib/x"), hao("usr/lib/hao/extra.dylib"), hao(overwritten)}, nil)
	f.files("c", metalEdit, metalSpec)
	f.files("d", []any{hao(metal)}, nil)
	l := f.ledger("a", "b", "c", "d")
	for path, want := range map[string]string{"usr/lib/x": "two-origins", metal: "dead-edits", "usr/lib/hao/extra.dylib": "inside-tree", overwritten: "superseded"} {
		if got := l.Entries[path].Chain; got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if got, want := writerNames(l.Entries["usr/lib/hao/extra.dylib"]), []string{"apple", "a (tree usr/lib/hao)", "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	// a pattern covers a name that holds a build's identity
	want := map[string]any{"usr/lib/x": chainOf("two-origins", "apple", "a", "b"), metal: chainOf("dead-edits", "oclp", "c", "d"),
		"usr/lib/hao/*.dylib": chainOf("inside-tree", "apple", "a (tree usr/lib/hao)", "b"), overwritten: chainOf("superseded", "oclp", "b")}
	if bad := f.lint(l, want); len(bad) != 0 {
		t.Errorf("%q", bad)
	}
}

func TestALayersFileIsABaseNotAWrite(t *testing.T) {
	f := newFixture(t)
	f.files("drivers", []any{map[string]any{"path": metalFramework, "tree": true, "layer": "hardware", "origin": map[string]any{"kind": "oclp"}}}, nil)
	f.files("a", metalEdit, metalSpec)
	l := f.ledger("drivers", "a")
	e := l.Entries[metal]
	if len(l.Entries) != 1 || e.Base.Kind != "oclp" || e.Base.Recipe != "drivers" || e.Chain != "" {
		t.Errorf("%+v", l.Entries)
	}
}

func TestASpecsOriginMustBeTheFiles(t *testing.T) {
	f := newFixture(t)
	f.files("a", metalEdit, map[string]any{"m.json": editSpec(metal, "apple", true)})
	l := f.ledger("a")
	want := []string{metal + ": a: spec origin apple, but " + metal + " comes from oclp (Metal 3802 Common (merge of " + metalFramework + "))"}
	if bad := f.lint(l, nil); !reflect.DeepEqual(bad, want) {
		t.Errorf("%q", bad)
	}
}

func TestAStaleExpectedChainIsRefused(t *testing.T) {
	f := newFixture(t)
	f.files("a", []any{hao("usr/lib/x")}, nil)
	f.files("b", []any{hao("usr/lib/y")}, nil)
	expected := map[string]any{"usr/lib/x": chainOf("two-origins", "apple", "a", "b")}
	want := []string{"usr/lib/x: listed in ledger-expected.json but no longer a chain: remove it"}
	if bad := f.lint(f.ledger("a", "b"), expected); !reflect.DeepEqual(bad, want) {
		t.Errorf("%q", bad)
	}
	// a set without one of its recipes is not held to it
	if bad := f.lint(f.ledger("a"), expected); len(bad) != 0 {
		t.Errorf("%q", bad)
	}
}

func TestARecipeEditingAFileOfItsOwnTree(t *testing.T) {
	f := newFixture(t)
	const kext = "EFI/OC/Kexts/HaoExec.kext"
	f.files("oc", []any{map[string]any{"path": kext, "origin": map[string]any{"kind": "hao", "row": "r"}, "tree": true},
		map[string]any{"path": kext + "/Contents/MacOS/HaoExec", "edits": "edits/s.json"}},
		map[string]any{"s.json": map[string]any{"format": 1, "path": kext + "/Contents/MacOS/HaoExec", "origin": map[string]any{"kind": "hao"},
			"edits": []any{map[string]any{"id": "s", "kind": "op", "op": "hao.stamp", "args": map[string]any{}, "reason": "x"}}}})
	e := f.ledger("oc").Entries[kext+"/Contents/MacOS/HaoExec"]
	if e.Chain != "" || len(e.Problems) != 0 || e.OwnTree == nil || e.OwnTree.Tree != kext || e.OwnTree.Row != "r" {
		t.Errorf("%+v", e)
	}
}

func TestFnmatchIsPythons(t *testing.T) {
	for _, c := range []struct {
		name, pattern string
		want          bool
	}{
		{"usr/lib/aot/7d8c.region", "usr/lib/aot/*.region", true},
		{"usr/lib/aot/sub/7d8c.region", "usr/lib/*.region", true}, // "*" crosses a "/"
		{"a.b", "a?b", true}, {"ab", "a?b", false}, {"a1", "a[0-9]", true}, {"ax", "a[!0-9]", true}, {"a(b)", "a(b)", true}, {"A", "a", false},
	} {
		if got := fnmatch(c.name, c.pattern); got != c.want {
			t.Errorf("fnmatch(%q, %q) = %v", c.name, c.pattern, got)
		}
	}
}
