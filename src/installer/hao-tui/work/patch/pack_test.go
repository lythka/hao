package patch

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The tests of this package write packs by hand, so that they can write wrong ones. The maker's tests apply what the
// maker writes.

func deflate(raw []byte) []byte {
	var z bytes.Buffer
	w, _ := flate.NewWriter(&z, flate.BestCompression)
	w.Write(raw)
	w.Close()
	return z.Bytes()
}

// assemble lays out a pack. BODIES are the stored bytes of the entries that have a body, in order; an entry's Body is
// filled in from them unless KEEP says the test set it itself.
func assemble(index Index, bodies [][]byte, keep bool) []byte {
	n := 0
	for i := range index.Patches {
		if b := index.Patches[i].Body; b != nil && !keep {
			b.Length, b.SHA256 = int64(len(bodies[n])), work.SHA256(bodies[n])
			n++
		}
	}
	length := 0
	var raw []byte
	for range 8 {
		at := int64(HeaderSize + length)
		for i := range index.Patches {
			if b := index.Patches[i].Body; b != nil && !keep {
				b.Offset = at
				at += b.Length
			}
		}
		raw, _ = MarshalIndex(index)
		if len(raw) == length {
			break
		}
		length = len(raw)
	}
	return pack(raw, bodies)
}

func pack(index []byte, bodies [][]byte) []byte {
	out := make([]byte, HeaderSize)
	copy(out, Magic)
	binary.BigEndian.PutUint32(out[8:], Version)
	binary.BigEndian.PutUint32(out[12:], uint32(len(index)))
	out = append(out, index...)
	for _, b := range bodies {
		out = append(out, b...)
	}
	return out
}

func open(t testing.TB, data []byte) (*Pack, error) {
	t.Helper()
	return Open(bytes.NewReader(data), int64(len(data)), work.SHA256(data))
}

type op []byte

func uv(x uint64) []byte { return binary.AppendUvarint(nil, x) }

func copyOp(source int, delta int64, length int64) op {
	z := uint64(delta) << 1
	if delta < 0 {
		z = uint64(-delta-1)<<1 | 1
	}
	return bytes.Join([][]byte{{OpCopy}, uv(uint64(source)), uv(z), uv(uint64(length))}, nil)
}
func insertOp(b []byte) op { return bytes.Join([][]byte{{OpInsert}, uv(uint64(len(b))), b}, nil) }
func groupOp(g int) op     { return append([]byte{OpGroup}, uv(uint64(g))...) }

func ops(list ...op) []byte {
	var out []byte
	for _, o := range list {
		out = append(out, o...)
	}
	return out
}

var (
	srcA = bytes.Repeat([]byte("The quick brown fox jumps over the lazy dog. "), 40)
	srcB = bytes.Repeat([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, 30)
)

func ref(name string, b []byte) SourceRef {
	return SourceRef{Name: name, Size: int64(len(b)), SHA256: work.SHA256(b)}
}

// splice is a right entry: 100 bytes of A, "ours", 50 bytes of B from 10, 20 bytes of A from 90 (backwards).
func splice() (Entry, []byte, []byte) {
	raw := ops(copyOp(0, 0, 100), insertOp([]byte("ours")), groupOp(1), copyOp(1, 10, 50), copyOp(0, -10, 20))
	want := bytes.Join([][]byte{srcA[:100], []byte("ours"), srcB[10:60], srcA[90:110]}, nil)
	e := Entry{Recipe: "test-recipe", Path: "usr/lib/thing", Input: work.SHA256(srcA), Kind: KindSplice,
		Sources: []SourceRef{ref(InputName, srcA), ref("other/b", srcB)},
		Output:  Output{Size: int64(len(want)), SHA256: work.SHA256(want), Mode: "0755", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "first", Reason: "the first part", Pieces: 2, Copied: 100, Inserted: 4},
			{ID: "second", Reason: "the second part", Pieces: 2, Copied: 70}},
		Copied: 170, Inserted: 4, Holds: Ours, Body: &Body{Size: int64(len(raw))}}
	return e, raw, want
}

var sources = Memory{InputName: srcA, "other/b": srcB}

func one(t testing.TB, e Entry, raw []byte) (*Patch, error) {
	t.Helper()
	p, err := open(t, assemble(Index{Scope: ScopeLocal, Patches: []Entry{e}}, [][]byte{deflate(raw)}, false))
	if err != nil {
		return nil, err
	}
	return p.Find(e.Recipe, e.Path, e.Input)
}

func TestSpliceApplies(t *testing.T) {
	e, raw, want := splice()
	p, err := one(t, e, raw)
	if err != nil {
		t.Fatal(err)
	}
	var counted int64
	p.Count = func(n int64) { counted += n }
	var out bytes.Buffer
	res, err := p.Apply(context.Background(), sources, &out)
	if err != nil || !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("apply: %v", err)
	}
	if res != (Result{Size: int64(len(want)), SHA256: work.SHA256(want), Copied: 170, Inserted: 4}) {
		t.Errorf("result %+v", res)
	}
	if counted != int64(len(srcA)+len(srcB)+len(want)) {
		t.Errorf("counted %d bytes: every byte hashed and written is counted once", counted)
	}
	var pieces []Piece
	if err := p.Pieces(context.Background(), func(pc Piece) error { pieces = append(pieces, pc); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(pieces) != 4 || pieces[3] != (Piece{Group: 1, At: 154, Length: 20, Copy: true, Source: 0, Offset: 90}) {
		t.Errorf("pieces %+v", pieces)
	}
}

func TestFileAndDoc(t *testing.T) {
	file := Entry{Recipe: "r", Path: "usr/lib/ours.dylib", Kind: KindFile, Sources: []SourceRef{ref("kit/ours.dylib", srcB)},
		Output: Output{Size: int64(len(srcB)), SHA256: work.SHA256(srcB), Mode: "0644", Owner: "0:0", Flags: []string{"restricted"}},
		Groups: []Group{{ID: "ours", Reason: "a file of hao", Pieces: 1, Copied: int64(len(srcB))}}, Copied: int64(len(srcB)), Holds: Ours}
	text := []byte("alpha\nbeta\n")
	made := []byte("alpha\ngamma\nbeta\n")
	changes := []byte(`[{"do":"text.insert","group":0,"after":"alpha\n","text":"gamma\n"}]` + "\n")
	doc := Entry{Recipe: "r", Path: "etc/list", Input: work.SHA256(text), Kind: KindDoc, Sources: []SourceRef{ref(InputName, text)},
		Output: Output{Size: int64(len(made)), SHA256: work.SHA256(made), Mode: "0644", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "gamma", Reason: "gamma is listed", Pieces: 1}}, Holds: Ours, Body: &Body{Size: int64(len(changes))}}
	p, err := open(t, assemble(Index{Scope: ScopeRelease, Patches: []Entry{doc, file}}, [][]byte{deflate(changes)}, false))
	if err != nil {
		t.Fatal(err)
	}
	src := Memory{"kit/ours.dylib": srcB, InputName: text}
	for _, c := range []struct {
		e    Entry
		want []byte
	}{{file, srcB}, {doc, made}} {
		pt, err := p.Find("r", c.e.Path, c.e.Input)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if _, err := pt.Apply(context.Background(), src, &out); err != nil || !bytes.Equal(out.Bytes(), c.want) {
			t.Errorf("%s: %v", c.e.Kind, err)
		}
	}
	// A file patch whose source is another file of the same size is refused, though its bytes were written.
	pt, _ := p.Find("r", file.Path, "")
	if _, err := pt.Apply(context.Background(), Memory{"kit/ours.dylib": bytes.ToUpper(srcA[:len(srcB)])}, io.Discard); err == nil {
		t.Error("another file was accepted as the source")
	}
	if _, err := p.Find("r", doc.Path, work.SHA256(made)); err == nil || !strings.Contains(err.Error(), "another form of this file") {
		t.Errorf("a patch for another input: %v", err)
	}
	if _, err := p.Find("r", "etc/none", ""); err == nil {
		t.Error("a patch that is not there was found")
	}
}

func TestApplyRefusals(t *testing.T) {
	e, raw, _ := splice()
	p, err := one(t, e, raw)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(srcA)
	changed[len(changed)-1] ^= 1
	for name, src := range map[string]Source{
		"a source with one other byte": Memory{InputName: changed, "other/b": srcB},
		"a shorter source":             Memory{InputName: srcA[:len(srcA)-1], "other/b": srcB},
		"a missing source":             Memory{InputName: srcA},
	} {
		var out bytes.Buffer
		_, err := p.Apply(context.Background(), src, &out)
		var stop *work.Stop
		if err == nil || !errors.As(err, &stop) {
			t.Errorf("%s: %v", name, err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: %d bytes were written before the sources were checked", name, out.Len())
		}
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	why := errors.New("the person stopped it")
	cancel(why)
	if _, err := p.Apply(ctx, sources, io.Discard); !errors.Is(err, why) {
		t.Errorf("a stopped job: %v", err)
	}
	if _, err := p.Apply(context.Background(), sources, failing{}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("a writer that fails: %v", err)
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// slow is a source that takes a while for each read, to see that a stopped job is noticed between reads.
type slow struct {
	Memory
	reads *int
}

type slowReader struct {
	io.ReaderAt
	reads *int
}

func (s slowReader) ReadAt(b []byte, off int64) (int, error) {
	*s.reads++
	return s.ReaderAt.ReadAt(b, off)
}

func (s slow) Open(name string) (io.ReaderAt, int64, error) {
	r, n, err := s.Memory.Open(name)
	return slowReader{r, s.reads}, n, err
}

func TestApplyEndsSoonAfterItsContext(t *testing.T) {
	big := bytes.Repeat([]byte{7}, 64*chunk)
	raw := ops(copyOp(0, 0, int64(len(big))))
	e := Entry{Recipe: "r", Path: "big", Input: work.SHA256(big), Kind: KindSplice, Sources: []SourceRef{ref(InputName, big)},
		Output: Output{Size: int64(len(big)), SHA256: work.SHA256(big), Mode: "0644", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "all", Reason: "all of it", Pieces: 1, Copied: int64(len(big))}}, Copied: int64(len(big)), Holds: Ours,
		Body: &Body{Size: int64(len(raw))}}
	p, err := one(t, e, raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	reads, stopped, counted := 0, 0, int64(0)
	p.Count = func(n int64) {
		if counted += n; stopped == 0 && counted >= int64(len(big))*3/2 { // the sources were hashed: in the middle of the copy
			stopped = reads
			cancel()
		}
	}
	_, err = p.Apply(ctx, slow{Memory{InputName: big}, &reads}, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if reads > stopped+2 {
		t.Errorf("%d reads after the job was stopped at the %dth: one piece more is the most", reads, stopped)
	}
	_ = time.Now
}

func TestApplyFile(t *testing.T) {
	e, raw, want := splice()
	p, _ := one(t, e, raw)
	dir := t.TempDir()
	path := filepath.Join(dir, "thing")
	os.WriteFile(path, []byte("the file before"), 0o644)
	if _, err := p.ApplyFile(context.Background(), Memory{InputName: srcA}, path); err == nil {
		t.Fatal("applied without a source")
	}
	if got, _ := os.ReadFile(path); string(got) != "the file before" {
		t.Error("a failed apply changed the file")
	}
	if names, _ := os.ReadDir(dir); len(names) != 1 {
		t.Errorf("a failed apply left %d files", len(names))
	}
	if _, err := p.ApplyFile(context.Background(), sources, path); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
		t.Error("the file is not the output")
	}
}

func TestLateIsNotApplied(t *testing.T) {
	e := Entry{Recipe: "r", Path: "System/Library/KernelCollections/BootKernelExtensions.kc", Kind: KindLate, Sources: []SourceRef{},
		Output: Output{Mode: "0644", Owner: "root:wheel", Flags: []string{}}, Groups: []Group{{ID: "link", Reason: "the kernel collection is linked on this Mac"}},
		Holds: Ours, Late: &LateCall{Name: "kc.link", Args: map[string]any{"collection": "boot", "arch": "x86_64"}}}
	p, err := open(t, assemble(Index{Scope: ScopeRelease, Patches: []Entry{e}}, nil, false))
	if err != nil {
		t.Fatal(err)
	}
	pt, _ := p.Find("r", e.Path, "")
	if _, err := pt.Apply(context.Background(), sources, io.Discard); !errors.Is(err, ErrLate) {
		t.Errorf("a late patch: %v", err)
	}
	if got := pt.Entry().Late.Reads(); len(got) != 4 || got[0] != "Library/Extensions" {
		t.Errorf("reads %v", got)
	}
}

// TestHostileIndex changes one thing of a right index at a time; every one must be refused when the pack is opened.
func TestHostileIndex(t *testing.T) {
	late := func(e *Entry) {
		*e = Entry{Recipe: "r", Path: "a", Kind: KindLate, Sources: []SourceRef{}, Output: Output{Mode: "0644", Owner: "root:wheel", Flags: []string{}},
			Groups: []Group{{ID: "g", Reason: "r"}}, Holds: Ours, Late: &LateCall{Name: "hao.stamp", Args: map[string]any{"kernel_collection": "a/b", "section": "__DATA,__hao"}}}
	}
	cases := map[string]func(x *Index, e *Entry){
		"scope":                  func(x *Index, e *Entry) { x.Scope = "world" },
		"recipe name":            func(x *Index, e *Entry) { e.Recipe = "Bad Name" },
		"empty recipe":           func(x *Index, e *Entry) { e.Recipe = "" },
		"absolute path":          func(x *Index, e *Entry) { e.Path = "/etc/passwd" },
		"path with ..":           func(x *Index, e *Entry) { e.Path = "usr/../../etc/passwd" },
		"path with a NUL":        func(x *Index, e *Entry) { e.Path = "usr/lib\x00/x" },
		"path with a newline":    func(x *Index, e *Entry) { e.Path = "usr/lib\n/x" },
		"path with //":           func(x *Index, e *Entry) { e.Path = "usr//lib" },
		"path ending in /":       func(x *Index, e *Entry) { e.Path = "usr/lib/" },
		"path too long":          func(x *Index, e *Entry) { e.Path = strings.Repeat("a", MaxName+1) },
		"input not a sha256":     func(x *Index, e *Entry) { e.Input = "ABCDEF" },
		"input not the source's": func(x *Index, e *Entry) { e.Input = work.SHA256(srcB) },
		"unknown kind":           func(x *Index, e *Entry) { e.Kind = "script" },
		"no sources":             func(x *Index, e *Entry) { e.Sources = []SourceRef{} },
		"sources null":           func(x *Index, e *Entry) { e.Sources = nil },
		"source twice":           func(x *Index, e *Entry) { e.Sources[1].Name = InputName },
		"source name ..":         func(x *Index, e *Entry) { e.Sources[1].Name = "../b" },
		"source size negative":   func(x *Index, e *Entry) { e.Sources[1].Size = -1 },
		"source size huge":       func(x *Index, e *Entry) { e.Sources[1].Size = MaxSize + 1 },
		"source sha256":          func(x *Index, e *Entry) { e.Sources[1].SHA256 = "00" },
		"output size negative":   func(x *Index, e *Entry) { e.Output.Size = -1 },
		"output size other":      func(x *Index, e *Entry) { e.Output.Size++ },
		"output sha256":          func(x *Index, e *Entry) { e.Output.SHA256 = strings.ToUpper(e.Output.SHA256) },
		"mode":                   func(x *Index, e *Entry) { e.Output.Mode = "755" },
		"mode setuid digits":     func(x *Index, e *Entry) { e.Output.Mode = "104755" },
		"owner":                  func(x *Index, e *Entry) { e.Output.Owner = "root" },
		"owner with a space":     func(x *Index, e *Entry) { e.Output.Owner = "root :wheel" },
		"flags null":             func(x *Index, e *Entry) { e.Output.Flags = nil },
		"unknown flag":           func(x *Index, e *Entry) { e.Output.Flags = []string{"nodump"} },
		"flags out of order":     func(x *Index, e *Entry) { e.Output.Flags = []string{"uchg", "hidden"} },
		"flag twice":             func(x *Index, e *Entry) { e.Output.Flags = []string{"uchg", "uchg"} },
		"no reasons":             func(x *Index, e *Entry) { e.Groups = []Group{} },
		"reason without text":    func(x *Index, e *Entry) { e.Groups[0].Reason = " " },
		"reason name":            func(x *Index, e *Entry) { e.Groups[0].ID = "First!" },
		"reason twice":           func(x *Index, e *Entry) { e.Groups[1].ID = e.Groups[0].ID },
		"negative count":         func(x *Index, e *Entry) { e.Groups[0].Copied, e.Groups[1].Copied = -1, 171 },
		"counts do not add up":   func(x *Index, e *Entry) { e.Copied++ },
		"bytes not accounted":    func(x *Index, e *Entry) { e.Groups[0].Inserted, e.Inserted = 5, 5 },
		"holds":                  func(x *Index, e *Entry) { e.Holds = "" },
		"derived without why":    func(x *Index, e *Entry) { e.Holds = Derived },
		"derived in a release": func(x *Index, e *Entry) {
			x.Scope, e.Holds, e.HoldsWhy = ScopeRelease, Derived, "shader code rewritten"
		},
		"no body":                func(x *Index, e *Entry) { e.Body = nil },
		"body size zero":         func(x *Index, e *Entry) { e.Body.Size = 0 },
		"late call on a splice":  func(x *Index, e *Entry) { e.Late = &LateCall{Name: "kc.link", Args: map[string]any{}} },
		"file with a body":       func(x *Index, e *Entry) { e.Kind = KindFile },
		"bytes with two sources": func(x *Index, e *Entry) { e.Kind = KindBytes },
		"doc that counts bytes":  func(x *Index, e *Entry) { e.Kind, e.Sources = KindDoc, e.Sources[:1] },
		"late: unknown function": func(x *Index, e *Entry) { late(e); e.Late.Name = "shell.run" },
		"late: missing argument": func(x *Index, e *Entry) { late(e); delete(e.Late.Args, "section") },
		"late: extra argument":   func(x *Index, e *Entry) { late(e); e.Late.Args["then"] = "rm" },
		"late: wrong type":       func(x *Index, e *Entry) { late(e); e.Late.Args["section"] = true },
		"late: path with ..":     func(x *Index, e *Entry) { late(e); e.Late.Args["kernel_collection"] = "../../x" },
		"late: with a source":    func(x *Index, e *Entry) { late(e); e.Sources = []SourceRef{ref("x", srcA)} },
		"late: with an output":   func(x *Index, e *Entry) { late(e); e.Output.SHA256 = work.SHA256(srcA) },
		"late: null arguments":   func(x *Index, e *Entry) { late(e); e.Late.Args = nil },
		"unknown feature":        func(x *Index, e *Entry) { x.Features = []string{"future-op-v2"} },
		"feature bad name":       func(x *Index, e *Entry) { x.Features = []string{"Bad!"} },
		"features out of order":  func(x *Index, e *Entry) { x.Features = []string{"b", "a"} },
		"feature repeated":       func(x *Index, e *Entry) { x.Features = []string{"a", "a"} },
	}
	for name, change := range cases {
		e, raw, _ := splice()
		x := Index{Scope: ScopeLocal, Patches: []Entry{e}}
		change(&x, &x.Patches[0])
		var bodies [][]byte
		if x.Patches[0].Body != nil {
			bodies = [][]byte{deflate(raw)}
		}
		if _, err := open(t, assemble(x, bodies, false)); err == nil {
			t.Errorf("%s: the pack was opened", name)
		}
	}
	// The right late entry itself is accepted, so the cases above fail for their own reason.
	var e Entry
	late(&e)
	if _, err := open(t, assemble(Index{Scope: ScopeRelease, Patches: []Entry{e}}, nil, false)); err != nil {
		t.Errorf("a right late entry: %v", err)
	}
}

// TestHostileLayout changes the bytes around a right index.
func TestHostileLayout(t *testing.T) {
	e, raw, _ := splice()
	body := deflate(raw)
	good := assemble(Index{Scope: ScopeLocal, Patches: []Entry{e}}, [][]byte{body}, false)
	n := int(binary.BigEndian.Uint32(good[12:]))
	index := good[HeaderSize : HeaderSize+n]
	respell := func(old, new string) []byte {
		if !bytes.Contains(index, []byte(old)) {
			t.Fatalf("the index has no %s", old)
		}
		return pack(bytes.Replace(index, []byte(old), []byte(new), 1), [][]byte{body})
	}
	with := func(change func(b []byte) []byte) []byte { return change(bytes.Clone(good)) }
	two := Index{Scope: ScopeLocal, Patches: []Entry{e, e}}
	two.Patches[1].Body = &Body{Size: e.Body.Size}
	swapped := Index{Scope: ScopeLocal, Patches: []Entry{e, e}}
	swapped.Patches[0].Path, swapped.Patches[1].Path = "usr/lib/z", "usr/lib/a"
	swapped.Patches[1].Body = &Body{Size: e.Body.Size}
	cases := map[string][]byte{
		"empty":                    {},
		"header only":              good[:HeaderSize],
		"magic":                    with(func(b []byte) []byte { b[0] = 'H'; return b }),
		"version 2":                with(func(b []byte) []byte { b[11] = 2; return b }),
		"index length past end":    with(func(b []byte) []byte { binary.BigEndian.PutUint32(b[12:], uint32(len(b))); return b }),
		"index length 4 GB":        with(func(b []byte) []byte { binary.BigEndian.PutUint32(b[12:], 0xffffffff); return b }),
		"index length 0":           with(func(b []byte) []byte { binary.BigEndian.PutUint32(b[12:], 0); return b }),
		"index cut short":          with(func(b []byte) []byte { binary.BigEndian.PutUint32(b[12:], uint32(n-1)); return b }),
		"bytes after the bodies":   append(bytes.Clone(good), 0),
		"body cut short":           good[:len(good)-1],
		"unknown key":              respell(`"scope":"local"`, `"scope":"local","sudo":true`),
		"key twice":                respell(`"scope":"local"`, `"scope":"release","scope":"local"`),
		"spaces":                   respell(`"scope":"local"`, `"scope": "local"`),
		"number as 1e2":            respell(`"copied":170`, `"copied":17e1`),
		"number with a fraction":   respell(`"copied":170`, `"copied":170.0`),
		"escaped letter":           respell(`"scope":"local"`, `"scope":"`+"\\"+`u006cocal"`),
		"array for an object":      pack([]byte("[]\n"), nil),
		"null":                     pack([]byte("null\n"), nil),
		"text after the index":     respell("}\n", "}\n{}"),
		"no newline at the end":    pack(index[:len(index)-1], [][]byte{body}),
		"the same patch twice":     assemble(two, [][]byte{body, body}, false),
		"patches out of order":     assemble(swapped, [][]byte{body, body}, false),
		"body offset in the index": respell(`"offset":`, `"offset":1`),
	}
	for name, data := range cases {
		if _, err := open(t, data); err == nil {
			t.Errorf("%s: the pack was opened", name)
		}
	}
	if _, err := Open(bytes.NewReader(good), int64(len(good)), work.SHA256(good[:len(good)-1])); err == nil {
		t.Error("a pack with another sha256 was opened")
	}
	if _, err := Open(bytes.NewReader(good), int64(len(good)), ""); err == nil {
		t.Error("a pack was opened without a sha256 to hold it against")
	}
	if _, err := open(t, good); err != nil {
		t.Errorf("the right pack: %v", err)
	}
}

// TestHostileOperations gives a right index wrong operations; every one must be refused by Apply, and by Pieces.
func TestHostileOperations(t *testing.T) {
	long := append([]byte{OpInsert}, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x02)
	cases := map[string][]byte{
		"unknown operation":         ops(op{9}, copyOp(0, 0, 174)),
		"operation 0":               ops(op{0}),
		"copy from source 2":        ops(copyOp(2, 0, 174)),
		"copy of nothing":           ops(copyOp(0, 0, 0), copyOp(0, 0, 174)),
		"copy past the source":      ops(copyOp(1, 290, 11), copyOp(0, 0, 163)),
		"copy longer than source":   ops(copyOp(1, 0, 301)),
		"copy from before 0":        ops(copyOp(0, -1, 174)),
		"copy offset overflows":     ops(op{OpCopy, 0, 0xfe, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01, 10}),
		"more than the output":      ops(copyOp(0, 0, 175)),
		"less than the output":      ops(copyOp(0, 0, 173)),
		"insert of nothing":         ops(insertOp(nil), copyOp(0, 0, 174)),
		"insert past the output":    ops(insertOp(bytes.Repeat([]byte{1}, 175))),
		"insert cut short":          ops(copyOp(0, 0, 100), op{OpInsert, 74, 1, 2, 3}),
		"insert length too large":   long,
		"number not shortest":       ops(op{OpCopy, 0x80, 0x00, 0, 100}),
		"number cut short":          ops(op{OpCopy, 0x80}),
		"reason 2":                  ops(groupOp(2), copyOp(0, 0, 174)),
		"the same reason again":     ops(copyOp(0, 0, 100), groupOp(0), copyOp(0, 0, 74)),
		"reason for nothing":        ops(copyOp(0, 0, 174), groupOp(1)),
		"reason named twice":        ops(groupOp(1), groupOp(0), copyOp(0, 0, 174)),
		"other counts than index":   ops(copyOp(0, 0, 174)),
		"other pieces than index":   ops(copyOp(0, 0, 50), copyOp(0, 0, 50), insertOp([]byte("ours")), groupOp(1), copyOp(1, 10, 50), copyOp(0, -10, 20)),
		"right pieces, wrong bytes": ops(copyOp(0, 0, 100), insertOp([]byte("OURS")), groupOp(1), copyOp(1, 10, 50), copyOp(0, -10, 20)),
	}
	for name, raw := range cases {
		e, _, _ := splice()
		e.Body.Size = int64(len(raw))
		p, err := one(t, e, raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var out bytes.Buffer
		if _, err := p.Apply(context.Background(), sources, &out); err == nil {
			t.Errorf("%s: applied", name)
		}
		if out.Len() > int(e.Output.Size) {
			t.Errorf("%s: %d bytes written for an output of %d", name, out.Len(), e.Output.Size)
		}
	}
	// The stored bytes: another sha256, more or fewer inflated bytes than the index says, not deflate at all.
	e, raw, _ := splice()
	stored := map[string]func(x *Index) [][]byte{
		"body sha256": func(x *Index) [][]byte {
			b := deflate(raw)
			x.Patches[0].Body.SHA256 = work.SHA256(srcA)
			return [][]byte{b}
		},
		"inflates longer": func(x *Index) [][]byte { return [][]byte{deflate(append(bytes.Clone(raw), 0))} },
		"inflates shorter": func(x *Index) [][]byte {
			x.Patches[0].Body.Size++
			return [][]byte{deflate(raw)}
		},
		"not deflate": func(x *Index) [][]byte { return [][]byte{bytes.Repeat([]byte{0xff}, 40)} },
	}
	for name, change := range stored {
		x := Index{Scope: ScopeLocal, Patches: []Entry{e.clone()}}
		bodies := change(&x)
		b := x.Patches[0].Body
		if b.SHA256 == "" {
			b.SHA256 = work.SHA256(bodies[0])
		}
		b.Length = int64(len(bodies[0]))
		raw1, _ := MarshalIndex(x)
		b.Offset = int64(HeaderSize + len(raw1))
		raw2, _ := MarshalIndex(x)
		if len(raw2) != len(raw1) {
			b.Offset = int64(HeaderSize + len(raw2))
			raw2, _ = MarshalIndex(x)
		}
		p, err := open(t, pack(raw2, bodies))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		pt, _ := p.Find(e.Recipe, e.Path, e.Input)
		if _, err := pt.Apply(context.Background(), sources, io.Discard); err == nil {
			t.Errorf("%s: applied", name)
		}
	}
	// A bytes patch never copies backwards.
	back := ops(copyOp(0, 10, 100), copyOp(0, -20, 1700))
	want := append(bytes.Clone(srcA[10:110]), srcA[90:1790]...)
	be := Entry{Recipe: "r", Path: "x", Input: work.SHA256(srcA), Kind: KindBytes, Sources: []SourceRef{ref(InputName, srcA)},
		Output: Output{Size: 1800, SHA256: work.SHA256(want), Mode: "0644", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "g", Reason: "r", Pieces: 2, Copied: 1800}}, Copied: 1800, Holds: Ours, Body: &Body{Size: int64(len(back))}}
	p, err := one(t, be, back)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Apply(context.Background(), sources, io.Discard); err == nil || !strings.Contains(err.Error(), "backwards") {
		t.Errorf("a bytes patch that copies backwards: %v", err)
	}
	be.Kind = KindSplice
	if p, err = one(t, be, back); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Apply(context.Background(), sources, io.Discard); err != nil {
		t.Errorf("the same as a splice: %v", err)
	}
}

func TestSpliceMayReplaceAFileItDoesNotRead(t *testing.T) {
	raw := ops(copyOp(0, 10, 50))
	e := Entry{Recipe: "r", Path: "usr/lib/cut.dylib", Input: work.SHA256(srcA), Kind: KindSplice, Sources: []SourceRef{ref("system/cache", srcB)},
		Output: Output{Size: 50, SHA256: work.SHA256(srcB[10:60]), Mode: "0644", Owner: "root:wheel", Flags: []string{}},
		Groups: []Group{{ID: "cut", Reason: "cut out of the cache", Pieces: 1, Copied: 50}}, Copied: 50, Holds: Ours, Body: &Body{Size: int64(len(raw))}}
	p, err := one(t, e, raw)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := p.Apply(context.Background(), Memory{"system/cache": srcB}, &out); err != nil || !bytes.Equal(out.Bytes(), srcB[10:60]) {
		t.Errorf("%v", err)
	}
}

func TestIndexIsACopy(t *testing.T) {
	e, raw, _ := splice()
	p, _ := open(t, assemble(Index{Scope: ScopeLocal, Patches: []Entry{e}}, [][]byte{deflate(raw)}, false))
	x := p.Index()
	x.Patches[0].Sources[0].SHA256, x.Patches[0].Body.Offset = "changed", 0
	pt, err := p.Find(e.Recipe, e.Path, e.Input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pt.Apply(context.Background(), sources, io.Discard); err != nil {
		t.Errorf("changing the copy changed the pack: %v", err)
	}
	raw2, _ := json.Marshal(p.Index())
	if strings.Contains(string(raw2), "changed") {
		t.Error("the index is not a copy")
	}
}

func TestOpenUnchecked(t *testing.T) {
	e, raw, _ := splice()
	data := assemble(Index{Scope: ScopeLocal, Patches: []Entry{e}}, [][]byte{deflate(raw)}, false)
	p, err := OpenUnchecked(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(p.Index().Patches) != 1 {
		t.Fatalf("OpenUnchecked valid pack: %v", err)
	}
	if _, err := OpenUnchecked(bytes.NewReader(data[:8]), 8); err == nil {
		t.Error("OpenUnchecked accepted truncated pack")
	}
}
