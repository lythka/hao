package make

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

func entry(recipe, path, in, out, kind string) patch.Entry {
	return patch.Entry{Recipe: recipe, Path: path, Input: in, Kind: kind, Output: patch.Output{SHA256: out}}
}

func TestChains(t *testing.T) {
	a, b, c, d := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	index := patch.Index{Patches: []patch.Entry{
		entry("first", "usr/lib/driver", a, b, patch.KindBytes),
		entry("second", "usr/lib/driver", b, c, patch.KindBytes),
		entry("second", "usr/lib/driver", a, d, patch.KindBytes), // the variant for a profile without "first"
		entry("third", "usr/lib/driver", c, d, patch.KindBytes),
		entry("kernel", "kc", "", "", patch.KindLate),
		entry("opencore", "config", "", "", patch.KindLate),
		entry("edits", "cache", a, b, patch.KindBytes),
		entry("edits", "cache", b, "", patch.KindLate), // one recipe: its edits, then its step during the build
	}}
	base := map[string]string{"usr/lib/driver": a, "cache": a}
	full := Chain(index, []string{"first", "second", "third", "kernel", "opencore", "edits"}, base)
	if len(full.Problems) != 0 || len(full.Used) != 7 || full.Final["usr/lib/driver"] != d || full.Final["kc"] != "" {
		t.Fatalf("the full order: %+v", full)
	}
	without := Chain(index, []string{"second", "kernel"}, base)
	if len(without.Problems) != 0 || without.Final["usr/lib/driver"] != d {
		t.Errorf("an order without the first recipe uses the variant: %+v", without)
	}
	if got := Unused(index, full, without); len(got) != 0 {
		t.Errorf("unused %v", got)
	}
	if got := Unused(index, full); len(got) != 1 || got[0] != 2 {
		t.Errorf("the variant is not needed by the full order alone: %v", got)
	}
	gap := Chain(index, []string{"first", "third"}, base)
	if len(gap.Problems) != 1 || !strings.Contains(gap.Problems[0], "third has no patch for the file bbbbbbbbbbbb") {
		t.Errorf("a gap: %v", gap.Problems)
	}
	other := Chain(index, []string{"first"}, map[string]string{"usr/lib/driver": c})
	if len(other.Problems) != 1 {
		t.Errorf("another base file: %v", other.Problems)
	}
	after := patch.Index{Patches: []patch.Entry{entry("kernel", "kc", "", "", patch.KindLate), entry("z-edit", "kc", a, b, patch.KindBytes)}}
	if w := Chain(after, []string{"kernel", "z-edit"}, nil); len(w.Problems) != 1 || !strings.Contains(w.Problems[0], "made during the build") {
		t.Errorf("an edit of a file made during the build: %v", w.Problems)
	}
}

func TestConvert(t *testing.T) {
	in := fixture()
	old := spec(t, `{"id":"flag","kind":"literal","base":"_one","limit":16,"find":"B0 01 5D","replace":"B0 00 5D","reason":"the flag is off"}`,
		`,"expect":{"`+work.SHA256(in)+`":"`+strings.Repeat("0", 64)+`"}`)
	files, err := Convert("fixture", old)
	if err != nil || len(files) != 1 || files[0].Spec.Kind != patch.KindBytes || files[0].Spec.Holds != patch.Ours || files[0].Spec.Expect != nil {
		t.Fatalf("%v %+v", err, files)
	}
	proof, err := Prove(context.Background(), "test", old, files[0].Spec, in, nil)
	if err != nil || !proof.Equal || proof.Expect != "differs" || files[0].Spec.Results[proof.Input].SHA256 != proof.Output {
		t.Fatalf("%v %+v", err, proof)
	}
	raw, _ := files[0].Spec.Marshal()
	again, err := ReadSpec(raw)
	if err != nil || again.Results[proof.Input].Size != int64(len(in)) {
		t.Fatalf("the written file does not read back: %v", err)
	}
	// The files of the repository: every spec reads and converts as format 2.
	specs, _ := filepath.Glob("../../../../../../patches/*/changes/*.json")
	legacy, _ := filepath.Glob("../../../../../../patches/*/edits/*.json")
	specs = append(specs, legacy...)
	if len(specs) == 0 {
		t.Skip("the recipes are not beside this module")
	}
	kinds := map[string]int{}
	for _, path := range specs {
		raw, _ := os.ReadFile(path)
		s, err := ReadSpec(raw)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if s.Format == 2 {
			kinds[s.Kind]++
			continue
		}
		files, err := Convert(strings.TrimSuffix(filepath.Base(path), ".json"), s)
		if err != nil || len(files) == 0 {
			t.Errorf("%s: %v", path, err)
		}
		for _, f := range files {
			kinds[f.Spec.Kind]++
		}
	}
	if kinds[patch.KindBytes] == 0 || kinds[patch.KindDoc] == 0 || kinds[patch.KindLate] == 0 {
		t.Errorf("kinds %v", kinds)
	}
	t.Log(len(specs), "specs became", kinds)
}

func TestFromChainLinksEachRecipeToTheOneBefore(t *testing.T) {
	in := fixture()
	one := spec(t, `{"id":"flag","kind":"literal","base":"_one","limit":16,"find":"B0 01 5D","replace":"B0 00 5D","reason":"the flag is off"}`, "")
	two := spec(t, `{"id":"lib","kind":"op","op":"macho.add-dylib","args":{"path":"/usr/lib/hao/a.dylib"},"reason":"the fix is loaded"}`, "")
	results, err := FromChain(context.Background(), in, []Link{{Recipe: "first", Spec: one, Attr: Attributes{Mode: "0755", Owner: "root:wheel"}},
		{Recipe: "second", Spec: two, Attr: Attributes{Mode: "0755", Owner: "root:wheel"}}})
	if err != nil || len(results) != 2 {
		t.Fatal(err)
	}
	b, _ := NewBuilder(patch.ScopeRelease)
	for _, r := range results {
		if _, err := b.Add(context.Background(), r.Patch); err != nil {
			t.Fatal(err)
		}
	}
	index := b.Index()
	w := Chain(index, []string{"first", "second"}, map[string]string{one.Path: work.SHA256(in)})
	if len(w.Problems) != 0 || len(w.Used) != 2 || w.Final[one.Path] != work.SHA256(results[1].Output) {
		t.Errorf("the links do not join: %+v", w)
	}
	// The second recipe alone has no patch for the file as it comes: a set without the first needs its own variant.
	if w := Chain(index, []string{"second"}, map[string]string{one.Path: work.SHA256(in)}); len(w.Problems) != 1 {
		t.Errorf("a set without the first recipe: %v", w.Problems)
	}
	if _, err := FromChain(context.Background(), in, []Link{{Recipe: "second", Spec: two}, {Recipe: "again", Spec: two}}); err == nil {
		t.Error("the same library added twice in a chain was accepted")
	}
}
