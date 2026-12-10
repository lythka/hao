package recipe

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
)

func TestPackEditsSingleAndChain(t *testing.T) {
	ctx := t.Context()
	orig := []byte("alpha=1\nbeta=2\n")
	mid := []byte("alpha=9\nbeta=2\n")
	final := []byte("alpha=9\nbeta=8\n")

	b, err := mk.NewBuilder(patch.ScopeRelease)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(ctx, mk.Patch{
		Recipe: "r-first", Path: "etc/demo.conf", Kind: patch.KindBytes, Input: work.SHA256(orig),
		Sources: []mk.File{mk.Bytes(patch.InputName, orig)}, Target: mk.Bytes("out", mid),
		Pieces: []mk.Piece{
			{Source: 0, Offset: 0, Length: 6},
			{Group: 0, Source: -1, Offset: 6, Length: 1},
			{Source: 0, Offset: 7, Length: int64(len(orig) - 7)},
		},
		Reasons: []mk.Reason{{ID: "e1", Text: "update alpha"}},
		Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(ctx, mk.Patch{
		Recipe: "r-second", Path: "etc/demo.conf", Kind: patch.KindBytes, Input: work.SHA256(mid),
		Sources: []mk.File{mk.Bytes(patch.InputName, mid)}, Target: mk.Bytes("out", final),
		Pieces: []mk.Piece{
			{Source: 0, Offset: 0, Length: 13},
			{Group: 0, Source: -1, Offset: 13, Length: 1},
			{Source: 0, Offset: 14, Length: int64(len(mid) - 14)},
		},
		Reasons: []mk.Reason{{ID: "e2", Text: "update beta"}},
		Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
	}); err != nil {
		t.Fatal(err)
	}

	packFile := filepath.Join(t.TempDir(), "patches.haop")
	f, err := os.Create(packFile)
	if err != nil {
		t.Fatal(err)
	}
	packSHA, err := b.Write(f)
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	pe, closePack, err := OpenPackEdits(packFile, packSHA, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closePack()

	// Single patch apply.
	var out bytes.Buffer
	if err := pe.Apply(ctx, Change{
		Path:  "etc/demo.conf",
		Specs: []EditSpec{{Recipe: "r-first", Spec: "changes/demo.json"}},
		Input: bytes.NewReader(orig), Size: int64(len(orig)),
	}, &out); err != nil {
		t.Fatalf("single apply: %v", err)
	}
	if !bytes.Equal(out.Bytes(), mid) {
		t.Fatalf("got %q, want %q", out.Bytes(), mid)
	}

	// Chained two-recipe apply (r-first -> r-second).
	out.Reset()
	if err := pe.Apply(ctx, Change{
		Path: "etc/demo.conf",
		Specs: []EditSpec{
			{Recipe: "r-first", Spec: "changes/demo.json"},
			{Recipe: "r-second", Spec: "changes/demo.json"},
		},
		Input: bytes.NewReader(orig), Size: int64(len(orig)),
	}, &out); err != nil {
		t.Fatalf("chain apply: %v", err)
	}
	if !bytes.Equal(out.Bytes(), final) {
		t.Fatalf("got %q, want %q", out.Bytes(), final)
	}

	// Strict mode refuses unknown input SHA256.
	wrong := []byte("alpha=0\nbeta=2\n")
	out.Reset()
	if err := pe.Apply(ctx, Change{
		Path:  "etc/demo.conf",
		Specs: []EditSpec{{Recipe: "r-first", Spec: "changes/demo.json"}},
		Input: bytes.NewReader(wrong), Size: int64(len(wrong)),
	}, &out); err == nil {
		t.Fatal("expected refusal for wrong input bytes")
	}
}

func TestFormat2ChangesInLedgerAndSpecEdits(t *testing.T) {
	top := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(top, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	header := strings.Repeat("# sample configuration comment line\n", 6)
	orig := header + "line1\nanchor\nline3\n"
	want := header + "line1\nanchor\ninserted\nline3\n"
	write("pipeline/order.txt", "r-doc\nr-late\n")
	write("pipeline/sets/demo.txt", "r-doc\nr-late\n")
	write("src/host-tools/tahoe-donors/recipes/intel-donors.json", `{"entries":[]}`)
	write("pipeline/targets/t.json", `{"model":"MacBookPro9,2","facts":{"gpu":["intel-ivb"],"cpu":[],"firmware":"none"},"oclp_hardware_profile":{}}`)
	write("packs/base.json", `{"phase":"base","recipes":["r-doc","r-late"]}`)
	write("patches/r-doc/patch.json", `{
		"pack":"base","stage":"oclp-hook","status":"product",
		"requires":{"os":"any","donor":"any","cpu":"any","gpu":"any","firmware":"any"},
		"files":[{"path":"etc/sample.txt","changes":"changes/sample.json","install":{"mode":"0644","owner":"root:wheel"}}]
	}`)
	write("patches/r-doc/changes/sample.json", `{
		"format":2,"path":"etc/sample.txt","kind":"doc","holds":"ours",
		"origin":{"kind":"apple","note":"sample"},
		"edits":[{"id":"add-line","kind":"op","op":"text.insert","args":{"after":"anchor\n","text":"inserted\n","unless_present":"inserted"},"reason":"add inserted line"}],
		"results":{"`+work.SHA256([]byte(orig))+`":{"sha256":"`+work.SHA256([]byte(want))+`","size":244}}
	}`)
	write("patches/r-late/patch.json", `{
		"pack":"base","stage":"oclp-hook","status":"product",
		"requires":{"os":"any","donor":"any","cpu":"any","gpu":"any","firmware":"any"},
		"files":[{"path":"System/Library/KernelCollections/BootKernelExtensions.kc","changes":"changes/bootkc.json","install":{"mode":"0644","owner":"root:wheel"}}]
	}`)
	write("patches/r-late/changes/bootkc.json", `{
		"format":2,"path":"System/Library/KernelCollections/BootKernelExtensions.kc","kind":"late",
		"origin":{"kind":"hao","note":"linked on target"},
		"edits":[{"id":"link-boot","kind":"op","op":"kc.link","args":{"collection":"boot"},"reason":"link boot kc"}],
		"late":{"name":"kc.link","args":{"collection":"boot","arch":"x86_64"}}
	}`)

	tree, err := Open(top)
	if err != nil {
		t.Fatal(err)
	}
	sysDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sysDir, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysDir, "etc/sample.txt"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "overlays")
	res, err := Make(t.Context(), nil, Config{
		Tree:   tree,
		Set:    tree.SetPath("demo"),
		Target: tree.TargetPath("t"),
		Donor:  "25G342",
		Golden: "26B131",
		Out:    outDir,
		System: sysDir,
		Packs:  []string{"base"},
		Edits:  SpecEdits{},
	})
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if res.Counts["made"] != 1 || res.Counts["deferred"] != 1 {
		t.Fatalf("unexpected counts: %+v, report: %+v", res.Counts, res.Report)
	}
	gotBytes, err := os.ReadFile(filepath.Join(outDir, "base/files/etc/sample.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != want {
		t.Fatalf("got %q, want %q", gotBytes, want)
	}
	var sawLate bool
	for _, o := range res.Report {
		if o.Path == "System/Library/KernelCollections/BootKernelExtensions.kc" && o.Outcome == "deferred" && strings.Contains(o.Reason, "kc.link") {
			sawLate = true
		}
	}
	if !sawLate {
		t.Fatalf("expected Format 2 late path to be deferred with kc.link: %+v", res.Report)
	}

	// End-to-end unified engine round-trip: compile Format 2 specs into patches.haop via BuildPack,
	// then run recipe.Make backed strictly by OpenPackEdits (no Fallback) and verify identical output.
	packPath := filepath.Join(t.TempDir(), "patches.haop")
	built, err := BuildPack(t.Context(), BuildPackConfig{
		Tree:   tree,
		Set:    tree.SetPath("demo"),
		Target: tree.TargetPath("t"),
		Donor:  "25G342",
		Golden: "26B131",
		System: sysDir,
		Scope:  patch.ScopeRelease,
		Out:    packPath,
	})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	if built.Patches != 2 || built.Docs != 1 || built.Late != 1 || len(built.ChainProblems) != 0 {
		t.Fatalf("unexpected BuildPack result: %+v", built)
	}
	pe, closePack, err := OpenPackEdits(packPath, built.SHA256, nil)
	if err != nil {
		t.Fatalf("OpenPackEdits: %v", err)
	}
	defer closePack()

	outPackDir := filepath.Join(t.TempDir(), "overlays-pack")
	resPack, err := Make(t.Context(), nil, Config{
		Tree:   tree,
		Set:    tree.SetPath("demo"),
		Target: tree.TargetPath("t"),
		Donor:  "25G342",
		Golden: "26B131",
		Out:    outPackDir,
		System: sysDir,
		Packs:  []string{"base"},
		Edits:  pe,
	})
	if err != nil {
		t.Fatalf("Make with PackEdits: %v", err)
	}
	if resPack.Counts["made"] != 1 || resPack.Counts["deferred"] != 1 {
		t.Fatalf("unexpected PackEdits counts: %+v", resPack.Counts)
	}
	gotPackBytes, err := os.ReadFile(filepath.Join(outPackDir, "base/files/etc/sample.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPackBytes) != want {
		t.Fatalf("PackEdits output %q != want %q", gotPackBytes, want)
	}
}
