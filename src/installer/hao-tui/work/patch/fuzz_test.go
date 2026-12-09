package patch

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// A pack is hostile until shown otherwise. These fuzz tests give the reader an index, operations and whole packs that
// nobody checked, and hold it to: no crash, no loop, no allocation from a number of the pack, and no output that
// Apply calls right unless its sha256 is the one the index names.

// limited fails the test when more is written than the index allows for the output.
type limited struct {
	t    *testing.T
	left int64
	buf  bytes.Buffer
}

func (l *limited) Write(b []byte) (int, error) {
	if l.left -= int64(len(b)); l.left < 0 {
		l.t.Fatalf("more was written than the output's size")
	}
	return l.buf.Write(b)
}

// applyAll opens DATA as a pack and applies every patch of it to the test's sources.
func applyAll(t *testing.T, data []byte) {
	p, err := parse(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}
	again, err := MarshalIndex(p.index)
	if err != nil || !bytes.Equal(again, data[HeaderSize:HeaderSize+len(again)]) {
		t.Fatalf("an index was accepted that is not in its one spelling")
	}
	for _, e := range p.index.Patches {
		if err := e.Check(); err != nil {
			t.Fatalf("an entry was accepted that does not pass its own check: %v", err)
		}
		pt, err := p.Find(e.Recipe, e.Path, e.Input)
		if err != nil {
			t.Fatalf("an entry of the index is not found: %v", err)
		}
		if e.Output.Size > 1<<22 {
			continue // right or wrong, it could only be slow: the sources here are small
		}
		out := &limited{t: t, left: e.Output.Size}
		res, err := pt.Apply(context.Background(), fuzzSources, out)
		if err != nil {
			continue
		}
		if got := work.SHA256(out.buf.Bytes()); got != e.Output.SHA256 || res.SHA256 != got || res.Size != e.Output.Size || int64(out.buf.Len()) != e.Output.Size {
			t.Fatalf("Apply called an output right that is not the one the index names")
		}
		_ = pt.Pieces(context.Background(), func(pc Piece) error {
			if pc.Length <= 0 || pc.At < 0 || pc.At+pc.Length > e.Output.Size || pc.Group < 0 || pc.Group >= len(e.Groups) {
				t.Fatalf("a piece outside the output: %+v", pc)
			}
			return nil
		})
	}
}

var fuzzSources = Memory{InputName: srcA, "other/b": srcB, "kit/ours.dylib": srcB, "doc": []byte(config)}

func seedPacks() [][]byte {
	e, raw, _ := splice()
	one := assemble(Index{Scope: ScopeLocal, Patches: []Entry{e}}, [][]byte{deflate(raw)}, false)
	file := Entry{Recipe: "r", Path: "usr/lib/ours.dylib", Kind: KindFile, Sources: []SourceRef{ref("kit/ours.dylib", srcB)},
		Output: Output{Size: int64(len(srcB)), SHA256: work.SHA256(srcB), Mode: "0644", Owner: "0:0", Flags: []string{"restricted"}},
		Groups: []Group{{ID: "ours", Reason: "a file of hao", Pieces: 1, Copied: int64(len(srcB))}}, Copied: int64(len(srcB)), Holds: Ours}
	changes := []byte(`[{"do":"plist.set","group":0,"key":["Misc","Debug","Target"],"value":0},{"do":"opencore.kernel-add","group":0,"bundles":["A.kext"],"entry":{"Enabled":true}}]` + "\n")
	made, _ := ChangeDoc([]byte(config), mustChanges(changes))
	doc := Entry{Recipe: "r", Path: "EFI/OC/config.plist", Input: work.SHA256([]byte(config)), Kind: KindDoc, Sources: []SourceRef{ref(InputName, []byte(config))},
		Output: Output{Size: int64(len(made)), SHA256: work.SHA256(made), Mode: "0644", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "set", Reason: "two changes", Pieces: 2}}, Holds: Ours, Body: &Body{Size: int64(len(changes))}}
	late := Entry{Recipe: "r", Path: "kc", Kind: KindLate, Sources: []SourceRef{}, Output: Output{Mode: "0644", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "g", Reason: "r"}}, Holds: Ours, Late: &LateCall{Name: "kc.link", Args: map[string]any{"collection": "boot", "arch": "x86_64", "allow_missing_kdk": true}}}
	e2 := e
	e2.Recipe = "z-recipe"
	e2.Body = &Body{Size: e.Body.Size}
	all := assemble(Index{Scope: ScopeLocal, Patches: []Entry{doc, late, file, e2}}, [][]byte{deflate(changes), deflate(raw)}, false)
	return [][]byte{one, all}
}

func mustChanges(raw []byte) []Change {
	c, err := parseChanges(raw)
	if err != nil {
		panic(err)
	}
	return c
}

// FuzzPack: whole packs.
func FuzzPack(f *testing.F) {
	for _, seed := range seedPacks() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) { applyAll(t, data) })
}

// FuzzIndex: the index alone, in a right header, with whatever bodies follow.
func FuzzIndex(f *testing.F) {
	for _, seed := range seedPacks() {
		n := int(binary.BigEndian.Uint32(seed[12:]))
		f.Add(seed[HeaderSize:HeaderSize+n], seed[HeaderSize+n:])
	}
	f.Add([]byte(`{"scope":"local","patches":[]}`+"\n"), []byte{})
	f.Fuzz(func(t *testing.T, index, rest []byte) {
		if len(index) > 1<<16 {
			return
		}
		applyAll(t, pack(index, [][]byte{rest}))
	})
}

// FuzzOperations: the operations alone, inflated, against a right entry whose counts the fuzzer may also choose. A
// second hand that is as simple as can be says what the operations make; the walker must agree with it whenever it
// accepts them, and must never hand out a piece that is outside a source or the output.
func FuzzOperations(f *testing.F) {
	_, raw, _ := splice()
	f.Add(raw, uint16(174), uint8(2), false)
	f.Add(ops(copyOp(0, 0, 100), insertOp([]byte("ours")), copyOp(0, 0, 70)), uint16(174), uint8(1), true)
	f.Add(ops(insertOp(bytes.Repeat([]byte{1}, 300))), uint16(300), uint8(1), false)
	f.Fuzz(func(t *testing.T, raw []byte, size uint16, groups uint8, inPlace bool) {
		e := Entry{Kind: KindSplice, Sources: []SourceRef{ref(InputName, srcA), ref("other/b", srcB)}, Output: Output{Size: int64(size)},
			Groups: make([]Group, 1+int(groups%4))}
		if inPlace {
			e.Kind, e.Sources = KindBytes, e.Sources[:1]
		}
		data := [][]byte{srcA, srcB}
		var out []byte
		last := Piece{}
		err := walk(context.Background(), &e, bytes.NewReader(raw), func(pc Piece, ins io.Reader) error {
			if pc.Length <= 0 || pc.At != int64(len(out)) || pc.At+pc.Length > int64(size) || pc.Group >= len(e.Groups) {
				t.Fatalf("a piece that cannot be: %+v", pc)
			}
			if pc.Copy {
				if pc.Source >= len(e.Sources) || pc.Offset < 0 || pc.Offset+pc.Length > int64(len(data[pc.Source])) {
					t.Fatalf("a copy outside its source: %+v", pc)
				}
				if inPlace && last.Copy && pc.Offset < last.Offset+last.Length {
					t.Fatalf("a bytes patch copied backwards: %+v after %+v", pc, last)
				}
				out = append(out, data[pc.Source][pc.Offset:pc.Offset+pc.Length]...)
				last = pc
				return nil
			}
			b, err := io.ReadAll(ins)
			out = append(out, b...)
			return err
		})
		if len(out) > int(size) {
			t.Fatalf("%d bytes for an output of %d", len(out), size)
		}
		if err == nil && len(raw) > 0 {
			t.Fatalf("operations were accepted against counts of zero") // the entry's reasons count nothing
		}
		// With the counts the operations really have, a stream that is otherwise right must be accepted, and then
		// make exactly what the second hand made.
		want, sums, ok := naive(raw, data[:len(e.Sources)], len(e.Groups), int64(size), inPlace)
		for i := range e.Groups {
			e.Groups[i] = Group{Pieces: sums[i].pieces, Copied: sums[i].copied, Inserted: sums[i].inserted}
		}
		out = out[:0]
		last = Piece{}
		err = walk(context.Background(), &e, bytes.NewReader(raw), func(pc Piece, ins io.Reader) error {
			if pc.Copy {
				out = append(out, data[pc.Source][pc.Offset:pc.Offset+pc.Length]...)
				return nil
			}
			b, err := io.ReadAll(ins)
			out = append(out, b...)
			return err
		})
		if (err == nil) != ok {
			t.Fatalf("the walker says %v, the second hand says right=%v", err, ok)
		}
		if ok && !bytes.Equal(out, want) {
			t.Fatalf("the walker and the second hand make different bytes")
		}
	})
}

// naive reads operations the plain way, all in memory, and says whether they are right in every respect.
func naive(raw []byte, sources [][]byte, groups int, size int64, inPlace bool) ([]byte, []tally, bool) {
	sums := make([]tally, groups)
	cursor := make([]int64, len(sources))
	var out []byte
	group, fresh := 0, false
	num := func() (uint64, bool) {
		x, n := binary.Uvarint(raw)
		if n <= 0 || len(binary.AppendUvarint(nil, x)) != n {
			return 0, false
		}
		raw = raw[n:]
		return x, true
	}
	for len(raw) > 0 {
		op := raw[0]
		raw = raw[1:]
		switch op {
		case OpGroup:
			g, ok := num()
			if !ok || g >= uint64(groups) || int(g) == group || fresh {
				return nil, sums, false
			}
			group, fresh = int(g), true
			continue
		case OpCopy:
			s, ok1 := num()
			z, ok2 := num()
			l, ok3 := num()
			if !ok1 || !ok2 || !ok3 || s >= uint64(len(sources)) || l == 0 || l > 1<<40 || z > 1<<40 {
				return nil, sums, false
			}
			off := cursor[s] + int64(z>>1)
			if z&1 == 1 {
				off = cursor[s] - int64(z>>1) - 1
				if inPlace {
					return nil, sums, false
				}
			}
			if off < 0 || off+int64(l) > int64(len(sources[s])) || int64(len(out))+int64(l) > size {
				return nil, sums, false
			}
			out = append(out, sources[s][off:off+int64(l)]...)
			cursor[s] = off + int64(l)
			sums[group].pieces++
			sums[group].copied += int64(l)
		case OpInsert:
			l, ok := num()
			if !ok || l == 0 || l > uint64(len(raw)) || int64(len(out))+int64(l) > size {
				return nil, sums, false
			}
			out = append(out, raw[:l]...)
			raw = raw[l:]
			sums[group].pieces++
			sums[group].inserted += int64(l)
		default:
			return nil, sums, false
		}
		fresh = false
	}
	return out, sums, !fresh && int64(len(out)) == size
}

// FuzzEntry: a right pack with numbers of its index and of its layout set by the fuzzer, written again in the one
// spelling, so that the checks behind the spelling are reached: sizes, offsets, counts, lengths.
func FuzzEntry(f *testing.F) {
	f.Add(uint8(0), int64(0), int64(0), int64(0), uint8(0), []byte{})
	f.Add(uint8(3), int64(-1), int64(1<<46), int64(7), uint8(1), []byte{OpCopy, 0, 0, 10})
	f.Fuzz(func(t *testing.T, which uint8, a, b, c int64, how uint8, raw []byte) {
		e, right, _ := splice()
		if len(raw) == 0 {
			raw = right
		}
		e.Body.Size = int64(len(raw))
		switch which % 12 {
		case 1:
			e.Sources[0].Size, e.Sources[1].Size = a, b
		case 2:
			e.Output.Size = a
		case 3:
			e.Groups[0].Copied, e.Groups[0].Inserted, e.Groups[1].Copied = a, b, c
			e.Copied, e.Inserted = a+c, b
		case 4:
			e.Groups[0].Pieces, e.Groups[1].Pieces = a, b
		case 5:
			e.Body.Size = a
		case 6:
			e.Copied, e.Inserted = a, b
		case 7:
			e.Output.Size, e.Copied, e.Groups[0].Copied = a, a-74, a-74-70
		case 8:
			e.Kind, e.Sources = KindBytes, e.Sources[:1]
		case 9:
			e.Sources[1].Name = InputName
		case 10:
			e.Kind, e.Sources, e.Copied, e.Inserted, e.Groups = KindDoc, e.Sources[:1], 0, 0, []Group{{ID: "g", Reason: "r", Pieces: a}}
		case 11:
			e.Kind, e.Body = KindFile, nil
		}
		x := Index{Scope: ScopeLocal, Patches: []Entry{e}}
		var bodies [][]byte
		if e.Body != nil {
			bodies = [][]byte{deflate(raw)}
		}
		data := assemble(x, bodies, false)
		if e.Body != nil && how%4 != 0 { // and the layout itself: where the body is said to be, and how long
			n := int(binary.BigEndian.Uint32(data[12:]))
			y := x
			body := *e.Body
			y.Patches = []Entry{e}
			y.Patches[0].Body = &body
			raw1, _ := MarshalIndex(y)
			_ = n
			switch how % 4 {
			case 1:
				body.Offset = b
			case 2:
				body.Length = c
			case 3:
				body.Offset, body.Length = int64(HeaderSize+len(raw1)), c
			}
			raw2, _ := MarshalIndex(y)
			data = pack(raw2, bodies)
		}
		applyAll(t, data)
	})
}

// FuzzDoc: a document and changes nobody checked. A list that is read must be written, read again and written the
// same; changes that parse must change it or be refused, never crash.
func FuzzDoc(f *testing.F) {
	for _, name := range []string{"scalars", "strings", "data", "containers", "top_list"} {
		for _, ext := range []string{".xml", ".bin"} {
			if b, err := os.ReadFile("testdata/plist/" + name + ext); err == nil {
				f.Add(b, []byte(`[{"do":"plist.set","group":0,"key":["alpha"],"value":{"$data":"AQI="}}]`))
			}
		}
	}
	f.Add([]byte(config), []byte(`[{"do":"opencore.kernel-add","group":0,"bundles":["A.kext"],"entry":{"Enabled":true},"after":"Lilu.kext"},{"do":"opencore.kernel-patch","group":0,"entry":{"Comment":"c"}}]`))
	f.Add([]byte("a\nb\n"), []byte(`[{"do":"text.insert","group":0,"after":"a\n","text":"x"}]`))
	f.Fuzz(func(t *testing.T, data, raw []byte) {
		if len(data) > 1<<16 || len(raw) > 1<<12 {
			return
		}
		if root, binary, err := ReadPlist(data); err == nil {
			first, err := WritePlist(root, binary)
			if err == nil {
				again, _, err := ReadPlist(first)
				if err != nil {
					t.Fatalf("a list hao wrote is not read: %v", err)
				}
				if second, err := WritePlist(again, binary); err != nil || !bytes.Equal(first, second) {
					t.Fatalf("a list read and written twice is not the same bytes (%v)", err)
				}
			}
		}
		changes, err := parseChanges(raw)
		if err != nil {
			return
		}
		if out, err := ChangeDoc(data, changes); err == nil && changes[0].Do != "text.insert" {
			if _, _, err := ReadPlist(out); err != nil {
				t.Fatalf("a changed list is not read: %v", err)
			}
		}
	})
}
