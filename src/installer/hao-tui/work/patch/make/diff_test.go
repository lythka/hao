package make

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// roundTrip makes the splice of TARGET from SOURCES, writes its pack, applies it with the real reader and Apply, and
// gives the pack. A pair the maker refuses to ship (nothing copied, or a patch larger than the file) gives nil: the
// test then holds the pieces themselves against the target.
func roundTrip(t testing.TB, sources [][]byte, target []byte, opt DiffOptions) []byte {
	t.Helper()
	ctx := context.Background()
	pieces, err := Diff(ctx, sources, target, opt)
	if err != nil {
		t.Fatal(err)
	}
	// The pieces alone, by a second hand: they must give the target whatever the pack says.
	var again []byte
	for _, p := range pieces {
		if p.Source < 0 {
			again = append(again, target[len(again):len(again)+int(p.Length)]...)
		} else {
			again = append(again, sources[p.Source][p.Offset:p.Offset+p.Length]...)
		}
	}
	if !bytes.Equal(again, target) {
		t.Fatalf("the pieces do not give the target (%d bytes for %d)", len(again), len(target))
	}
	p := Patch{Recipe: "test", Path: "a/file", Kind: patch.KindSplice, Mode: "0644", Owner: "root:wheel", Target: Bytes("output", target),
		Reasons: []Reason{{"change", "a change"}}, Pieces: pieces, Holds: patch.Ours}
	for i, s := range sources {
		name := patch.InputName
		if i > 0 {
			name = fmt.Sprintf("other/%d", i)
		}
		p.Sources = append(p.Sources, Bytes(name, s))
	}
	b, _ := NewBuilder(patch.ScopeRelease)
	e, err := b.Add(ctx, p) // Add applies it and compares
	var refused *Refused
	if errors.As(err, &refused) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var pack bytes.Buffer
	sum, err := b.Write(&pack)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := patch.Open(bytes.NewReader(pack.Bytes()), int64(pack.Len()), sum)
	if err != nil {
		t.Fatal(err)
	}
	found, err := opened.Find(e.Recipe, e.Path, e.Input)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := found.Apply(ctx, fileSource(p.Sources), &out); err != nil || !bytes.Equal(out.Bytes(), target) {
		t.Fatalf("apply does not give the target: %v", err)
	}
	return pack.Bytes()
}

func random(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// mutate is B with COUNT changes of the kinds real files see: bytes replaced, inserted, deleted, a block moved, a
// block repeated.
func mutate(r *rand.Rand, b []byte, count int) []byte {
	out := slices.Clone(b)
	for range count {
		if len(out) == 0 {
			out = append(out, random(r, 1+r.IntN(40))...)
			continue
		}
		at, n := r.IntN(len(out)), 1+r.IntN(64)
		end := min(len(out), at+n)
		switch r.IntN(5) {
		case 0:
			copy(out[at:end], random(r, end-at))
		case 1:
			out = slices.Insert(out, at, random(r, n)...)
		case 2:
			out = slices.Delete(out, at, end)
		case 3:
			block := slices.Clone(out[at:end])
			out = slices.Delete(out, at, end)
			out = slices.Insert(out, r.IntN(len(out)+1), block...)
		case 4:
			out = slices.Insert(out, r.IntN(len(out)+1), out[at:end]...)
		}
	}
	return out
}

func TestMakeThenApplyGivesTheTarget(t *testing.T) {
	r := rand.New(rand.NewPCG(27, 2026))
	base := random(r, 200_000)
	text := bytes.Repeat([]byte("the same line again and again\n"), 5000)
	reversed := slices.Clone(base)
	slices.Reverse(reversed)
	zeros := make([]byte, 3<<20)
	sparse := slices.Clone(zeros)
	sparse[1<<20], sparse[2<<20] = 1, 2
	nasty := []struct {
		name           string
		source, target []byte
		inserted       int64 // the most bytes that may be inserted; -1: any
	}{
		{"both empty", nil, nil, 0},
		{"empty source", nil, base[:1000], -1},
		{"empty target", base, nil, 0},
		{"equal", base, base, 0},
		{"equal and tiny", []byte("a"), []byte("a"), -1},
		{"shorter than a seed", []byte("0123456789"), []byte("0123456789"), -1},
		{"shifted by one byte", base, base[1:], 0},
		{"shifted the other way", base[1:], base, 1},
		{"one byte put in front", base, append([]byte{0xee}, base...), 1},
		{"one byte changed in the middle", base, slices.Concat(base[:100_000], []byte{base[100_000] ^ 1}, base[100_001:]), 1},
		{"reversed", base, reversed, -1},
		{"the two halves swapped", base, slices.Concat(base[100_000:], base[:100_000]), 0},
		{"twice the source", base, slices.Concat(base, base), 0},
		{"a prefix", base, base[:77_777], 0},
		{"a very large run of zeros", zeros, zeros[:2<<20], 0},
		{"a run of zeros with two bytes set", zeros, sparse, 2},
		{"zeros from text", text, zeros[:100_000], -1},
		{"repeated text, a line taken out", text, slices.Concat(text[:3000], text[3030:]), 0},
		{"nothing in common", base, random(r, 100_000), -1},
	}
	for _, c := range nasty {
		pieces, err := Diff(context.Background(), [][]byte{c.source}, c.target, DiffOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, inserted := Totals(pieces); c.inserted >= 0 && inserted > c.inserted {
			t.Errorf("%s: %d bytes inserted, at most %d are needed", c.name, inserted, c.inserted)
		}
		roundTrip(t, [][]byte{c.source}, c.target, DiffOptions{})
	}
	for i := range 300 {
		source := mutate(r, base[:r.IntN(60_000)], r.IntN(4))
		target := mutate(r, source, r.IntN(30))
		opt := DiffOptions{Seed: 8 + r.IntN(9), Min: 8 + r.IntN(40), Table: 1 << (6 + r.IntN(14))}
		sources := [][]byte{source}
		if i%3 == 0 { // more sources, one of them empty
			other := mutate(r, base[60_000:60_000+r.IntN(30_000)], 2)
			target = slices.Concat(target, other[len(other)/3:], target[:len(target)/2])
			sources = append(sources, nil, other)
		}
		roundTrip(t, sources, target, opt)
	}
}

func TestSamplingLargeSourcesStillFindsLongCopies(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	source := random(r, 1<<20)
	target := slices.Concat(random(r, 1000), source[300_000:600_000], random(r, 1000), source[:200_000])
	// A table of 4096 entries for a megabyte: every 256th offset. Copies far longer than that are still found.
	pieces, err := Diff(context.Background(), [][]byte{source}, target, DiffOptions{Table: 1 << 12})
	if err != nil {
		t.Fatal(err)
	}
	if copied, inserted := Totals(pieces); inserted > 2000+2*256+2*16 || copied < 499_000 {
		t.Errorf("copied %d, inserted %d", copied, inserted)
	}
	roundTrip(t, [][]byte{source}, target, DiffOptions{Table: 1 << 12})
}

func TestTheSameInputGivesTheSamePack(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	source := random(r, 300_000)
	target := mutate(r, source, 200)
	first := roundTrip(t, [][]byte{source}, target, DiffOptions{})
	if first == nil {
		t.Fatal("the pair was refused")
	}
	for range 3 {
		if !bytes.Equal(roundTrip(t, [][]byte{slices.Clone(source)}, slices.Clone(target), DiffOptions{}), first) {
			t.Fatal("the same two files gave another pack")
		}
	}
}

func TestPackOrderDoesNotDependOnAdding(t *testing.T) {
	ctx := context.Background()
	in := bytes.Repeat([]byte("0123456789abcdef"), 100)
	patches := make([]Patch, 5)
	for i := range patches {
		out := slices.Clone(in)
		out[100*i] ^= 0xff
		pieces, _ := Diff(ctx, [][]byte{in}, out, DiffOptions{})
		patches[i] = Patch{Recipe: fmt.Sprintf("recipe-%d", 4-i), Path: "a/file", Kind: patch.KindSplice, Mode: "0644", Owner: "root:wheel",
			Sources: []File{Bytes(patch.InputName, in)}, Target: Bytes("output", out), Reasons: []Reason{{"change", "a change"}}, Pieces: pieces, Holds: patch.Ours}
	}
	var packs [][]byte
	for _, order := range [][]int{{0, 1, 2, 3, 4}, {4, 3, 2, 1, 0}, {2, 0, 4, 1, 3}} {
		b, _ := NewBuilder(patch.ScopeRelease)
		for _, i := range order {
			if _, err := b.Add(ctx, patches[i]); err != nil {
				t.Fatal(err)
			}
		}
		var pack bytes.Buffer
		if _, err := b.Write(&pack); err != nil {
			t.Fatal(err)
		}
		packs = append(packs, pack.Bytes())
	}
	if !bytes.Equal(packs[0], packs[1]) || !bytes.Equal(packs[0], packs[2]) {
		t.Error("the pack depends on the order its patches were added in")
	}
}

func TestMakerRefusals(t *testing.T) {
	ctx := context.Background()
	r := rand.New(rand.NewPCG(9, 9))
	in, out := random(r, 5000), random(r, 5000)
	add := func(scope string, change func(p *Patch)) error {
		target := slices.Concat(in[:4000], []byte("ours"), in[4000:])
		pieces, _ := Diff(ctx, [][]byte{in}, target, DiffOptions{})
		p := Patch{Recipe: "test", Path: "a/file", Kind: patch.KindSplice, Mode: "0644", Owner: "root:wheel", Sources: []File{Bytes(patch.InputName, in)},
			Target: Bytes("output", target), Reasons: []Reason{{"change", "a change"}}, Pieces: pieces, Holds: patch.Ours}
		change(&p)
		b, _ := NewBuilder(scope)
		_, err := b.Add(ctx, p)
		return err
	}
	refused := func(name string, err error, want bool) {
		t.Helper()
		var r *Refused
		if errors.As(err, &r) != want || (err == nil) == want {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused("a right patch", add(patch.ScopeRelease, func(p *Patch) {}), false)
	if err := add(patch.ScopeRelease, func(p *Patch) {}); err != nil {
		t.Fatal(err)
	}
	refused("nothing copied", add(patch.ScopeLocal, func(p *Patch) {
		p.Target = Bytes("output", out)
		p.Pieces = []Piece{{Source: -1, Length: int64(len(out))}}
	}), true)
	refused("a patch larger than its file", add(patch.ScopeLocal, func(p *Patch) {
		target := slices.Concat(in[:4], out) // 4 bytes copied, 5000 that do not compress
		p.Target = Bytes("output", target)
		p.Pieces = []Piece{{Source: 0, Length: 4}, {Source: -1, Length: int64(len(out))}}
	}), true)
	refused("derived bytes in a release", add(patch.ScopeRelease, func(p *Patch) { p.Holds, p.HoldsWhy = patch.Derived, "shader code rewritten" }), true)
	refused("derived bytes in a local pack", add(patch.ScopeLocal, func(p *Patch) { p.Holds, p.HoldsWhy = patch.Derived, "shader code rewritten" }), false)
	refused("no reason", add(patch.ScopeLocal, func(p *Patch) { p.Reasons = nil }), true)
	for name, change := range map[string]func(p *Patch){
		"holds not said":         func(p *Patch) { p.Holds = "" },
		"derived without why":    func(p *Patch) { p.Holds = patch.Derived },
		"pieces short of target": func(p *Patch) { p.Pieces = p.Pieces[:1] },
		"pieces that lie":        func(p *Patch) { p.Pieces[0].Offset += 3 },
		"a path with ..":         func(p *Patch) { p.Path = "a/../b" },
		"a wrong mode":           func(p *Patch) { p.Mode = "rwx" },
	} {
		if err := add(patch.ScopeLocal, change); err == nil {
			t.Errorf("%s: added", name)
		}
	}
	// Two patches of one recipe for the same path and input.
	b, _ := NewBuilder(patch.ScopeLocal)
	target := slices.Concat(in, []byte("x"))
	pieces, _ := Diff(ctx, [][]byte{in}, target, DiffOptions{})
	p := Patch{Recipe: "test", Path: "a/file", Kind: patch.KindSplice, Mode: "0644", Owner: "root:wheel", Sources: []File{Bytes(patch.InputName, in)},
		Target: Bytes("output", target), Reasons: []Reason{{"change", "a change"}}, Pieces: pieces, Holds: patch.Ours}
	if _, err := b.Add(ctx, p); err != nil {
		t.Fatal(err)
	}
	_, err := b.Add(ctx, p)
	refused("the same patch twice", err, true)
	if _, err := NewBuilder("world"); err == nil {
		t.Error("a pack for an unknown scope")
	}
}

func FuzzMakeThenApply(f *testing.F) {
	f.Add([]byte("the quick brown fox jumps over the lazy dog, twice over"), []byte("the quick brown fox jumps over the lazy dog, twice over!"), uint8(16), uint8(24), uint8(4))
	f.Add([]byte{}, []byte{}, uint8(8), uint8(8), uint8(0))
	f.Add(bytes.Repeat([]byte{0}, 300), bytes.Repeat([]byte{0}, 299), uint8(9), uint8(100), uint8(20))
	f.Fuzz(func(t *testing.T, source, target []byte, seed, least, table uint8) {
		opt := DiffOptions{Seed: int(seed), Min: int(least), Table: 1 << (table % 20)}
		roundTrip(t, [][]byte{source}, target, opt)
		roundTrip(t, [][]byte{target, source}, slices.Concat(source, target, source), opt)
	})
}
