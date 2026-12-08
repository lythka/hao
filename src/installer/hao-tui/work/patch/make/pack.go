package make

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// File is a source a patch reads, or the file it is to make.
type File struct {
	Name string
	R    io.ReaderAt
	Size int64
}

// Bytes is a File of bytes in memory.
func Bytes(name string, b []byte) File {
	return File{Name: name, R: bytes.NewReader(b), Size: int64(len(b))}
}

// Piece is one piece of an output: LENGTH bytes copied from a source, or LENGTH bytes of ours, which the maker reads
// from the file that is to be made.
type Piece struct {
	Group  int   // index into the reasons
	Source int   // index into the sources; -1 for bytes of ours
	Offset int64 // in the source
	Length int64
}

// Reason is why some pieces are there.
type Reason struct{ ID, Text string }

// Patch is what the maker is given for one entry.
type Patch struct {
	Recipe, Path string
	Kind         string
	// Input is the sha256 of the file at Path that this replaces, for a patch that does not read it (a file patch, a
	// splice of other sources). A patch with a source named "input" takes it from there.
	Input   string
	Sources []File
	Target  File // the file to make; not for a late patch
	Mode    string
	Owner   string
	Flags   []string
	Reasons []Reason
	Pieces  []Piece        // bytes and splice
	Changes []patch.Change // doc
	Late    *patch.LateCall
	// Holds says what the bytes of ours are: patch.Ours, or patch.Derived (the source's own code in a changed form)
	// with HoldsWhy. It is declared by whoever makes the change, never worked out from sizes.
	Holds, HoldsWhy string
}

// Builder collects patches and writes the pack.
type Builder struct {
	scope   string
	entries []patch.Entry
	bodies  [][]byte
	// Operations, when set, is given the operations of each added patch before they are deflated, for measuring
	// what another compressor would make of them.
	Operations func(e patch.Entry, raw []byte)
}

// NewBuilder begins a pack for SCOPE: patch.ScopeRelease or patch.ScopeLocal.
func NewBuilder(scope string) (*Builder, error) {
	if scope != patch.ScopeRelease && scope != patch.ScopeLocal {
		return nil, fmt.Errorf("a pack is for a release or local, not %q", scope)
	}
	return &Builder{scope: scope}, nil
}

// Refused is the maker's no: the patch would be wrong to ship. There is no switch for it.
type Refused struct{ Why string }

func (r *Refused) Error() string { return r.Why }

func refusef(format string, a ...any) error { return &Refused{fmt.Sprintf(format, a...)} }

func hashFile(ctx context.Context, f File) (string, error) {
	h := sha256.New()
	buf := make([]byte, 256<<10)
	for off := int64(0); off < f.Size; {
		if err := ctx.Err(); err != nil {
			return "", context.Cause(ctx)
		}
		n := int(min(int64(len(buf)), f.Size-off))
		if _, err := io.ReadFull(io.NewSectionReader(f.R, off, int64(n)), buf[:n]); err != nil {
			return "", fmt.Errorf("%s: %w", f.Name, err)
		}
		h.Write(buf[:n])
		off += int64(n)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func putUvarint(w *bytes.Buffer, x uint64) {
	var b [binary.MaxVarintLen64]byte
	w.Write(b[:binary.PutUvarint(b[:], x)])
}

// Add makes the entry and its operations, refuses what may not be shipped, and proves the patch by applying it with
// patch.Apply to the sources it was given. Nothing is added when any of that fails.
func (b *Builder) Add(ctx context.Context, p Patch) (patch.Entry, error) {
	e := patch.Entry{Recipe: p.Recipe, Path: p.Path, Kind: p.Kind, Input: p.Input, Sources: []patch.SourceRef{},
		Output: patch.Output{Mode: p.Mode, Owner: p.Owner, Flags: slices.Clone(p.Flags)},
		Holds:  p.Holds, HoldsWhy: p.HoldsWhy, Late: p.Late}
	if e.Output.Flags == nil {
		e.Output.Flags = []string{}
	}
	slices.Sort(e.Output.Flags)
	if e.Holds == "" && (p.Kind == patch.KindLate || p.Kind == patch.KindFile) {
		e.Holds = patch.Ours // neither kind has bytes of the pack
	}
	if e.Holds == patch.Derived && b.scope == patch.ScopeRelease {
		return e, refusef("%s: its inserted bytes hold a source's code in changed form (%s). A release carries no such bytes; this patch is made on the Mac that uses it, or goes into a local pack",
			p.Path, p.HoldsWhy)
	}
	if len(p.Reasons) == 0 {
		return e, refusef("%s: a patch says why it is there", p.Path)
	}
	for _, r := range p.Reasons {
		e.Groups = append(e.Groups, patch.Group{ID: r.ID, Reason: r.Text})
	}
	for _, s := range p.Sources {
		sum, err := hashFile(ctx, s)
		if err != nil {
			return e, err
		}
		e.Sources = append(e.Sources, patch.SourceRef{Name: s.Name, Size: s.Size, SHA256: sum})
		if s.Name == patch.InputName {
			if p.Input != "" && p.Input != sum {
				return e, fmt.Errorf("%s: the input given is not the input named", p.Path)
			}
			e.Input = sum
		}
	}
	var raw bytes.Buffer
	switch p.Kind {
	case patch.KindLate:
		e.Groups[0].Pieces = 0
	case patch.KindFile:
		if len(e.Sources) != 1 {
			return e, fmt.Errorf("%s: a file patch has one source", p.Path)
		}
		e.Output.Size, e.Output.SHA256 = e.Sources[0].Size, e.Sources[0].SHA256
		e.Copied, e.Groups[0].Pieces, e.Groups[0].Copied = e.Output.Size, 1, e.Output.Size
	case patch.KindDoc:
		for _, c := range p.Changes {
			if c.Group < 0 || c.Group >= len(e.Groups) {
				return e, fmt.Errorf("%s: a change names a reason that is not there", p.Path)
			}
			e.Groups[c.Group].Pieces++
		}
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(p.Changes); err != nil {
			return e, err
		}
	case patch.KindBytes, patch.KindSplice:
		if err := encodePieces(ctx, &raw, &e, p); err != nil {
			return e, err
		}
		if e.Copied == 0 {
			return e, refusef("%s: nothing of it is copied from a source: that is shipping the file itself, not a patch", p.Path)
		}
	default:
		return e, fmt.Errorf("%s: %q is not a kind of patch", p.Path, p.Kind)
	}
	if p.Kind != patch.KindLate && p.Kind != patch.KindFile {
		sum, err := hashFile(ctx, p.Target)
		if err != nil {
			return e, err
		}
		e.Output.Size, e.Output.SHA256 = p.Target.Size, sum
	}
	var body []byte
	if raw.Len() > 0 {
		var z bytes.Buffer
		fw, _ := flate.NewWriter(&z, flate.BestCompression)
		if _, err := fw.Write(raw.Bytes()); err != nil {
			return e, err
		}
		if err := fw.Close(); err != nil {
			return e, err
		}
		body = z.Bytes()
		sum := sha256.Sum256(body)
		e.Body = &patch.Body{Offset: patch.HeaderSize, Length: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), Size: int64(raw.Len())}
		if e.Body.Length > e.Output.Size {
			return e, refusef("%s: its patch is %d bytes and the file it makes is %d: that is shipping the file itself, not a patch",
				p.Path, e.Body.Length, e.Output.Size)
		}
	}
	if err := e.Check(); err != nil {
		return e, fmt.Errorf("%s: %w", p.Path, err)
	}
	for _, have := range b.entries {
		if have.Recipe == e.Recipe && have.Path == e.Path && have.Input == e.Input {
			return e, refusef("%s: %s has two patches for the same input", p.Path, p.Recipe)
		}
	}
	if p.Kind != patch.KindLate {
		if err := prove(ctx, b.scope, e, body, p.Sources); err != nil {
			return e, fmt.Errorf("%s: the patch that was made does not make the file: %w", p.Path, err)
		}
	}
	if b.Operations != nil && raw.Len() > 0 {
		b.Operations(e, raw.Bytes())
	}
	b.entries, b.bodies = append(b.entries, e), append(b.bodies, body)
	return e, nil
}

// encodePieces writes the operations of P and counts them into E.
func encodePieces(ctx context.Context, raw *bytes.Buffer, e *patch.Entry, p Patch) error {
	cursor := make([]int64, len(p.Sources))
	group := 0
	var at int64
	buf := make([]byte, 256<<10)
	for i, pc := range p.Pieces {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if pc.Group < 0 || pc.Group >= len(e.Groups) || pc.Length <= 0 || pc.Source >= len(p.Sources) || pc.Length > p.Target.Size-at {
			return fmt.Errorf("%s: piece %d cannot be", p.Path, i)
		}
		if pc.Group != group {
			raw.WriteByte(patch.OpGroup)
			putUvarint(raw, uint64(pc.Group))
			group = pc.Group
		}
		g := &e.Groups[group]
		g.Pieces++
		if pc.Source < 0 {
			raw.WriteByte(patch.OpInsert)
			putUvarint(raw, uint64(pc.Length))
			for done := int64(0); done < pc.Length; {
				n := int(min(int64(len(buf)), pc.Length-done))
				if _, err := io.ReadFull(io.NewSectionReader(p.Target.R, at+done, int64(n)), buf[:n]); err != nil {
					return err
				}
				raw.Write(buf[:n])
				done += int64(n)
			}
			g.Inserted += pc.Length
			e.Inserted += pc.Length
		} else {
			if pc.Offset < 0 || pc.Offset > p.Sources[pc.Source].Size-pc.Length {
				return fmt.Errorf("%s: piece %d copies what its source does not have", p.Path, i)
			}
			raw.WriteByte(patch.OpCopy)
			putUvarint(raw, uint64(pc.Source))
			if d := pc.Offset - cursor[pc.Source]; d >= 0 {
				putUvarint(raw, uint64(d)<<1)
			} else {
				putUvarint(raw, uint64(-d-1)<<1|1)
			}
			putUvarint(raw, uint64(pc.Length))
			cursor[pc.Source] = pc.Offset + pc.Length
			g.Copied += pc.Length
			e.Copied += pc.Length
		}
		at += pc.Length
	}
	if at != p.Target.Size {
		return fmt.Errorf("%s: its pieces make %d bytes of %d", p.Path, at, p.Target.Size)
	}
	return nil
}

type fileSource []File

func (f fileSource) Open(name string) (io.ReaderAt, int64, error) {
	for _, s := range f {
		if s.Name == name {
			return s.R, s.Size, nil
		}
	}
	return nil, 0, fmt.Errorf("no file was given for %q", name)
}

// prove writes a pack of the one entry and applies it with the real reader and the real Apply.
func prove(ctx context.Context, scope string, e patch.Entry, body []byte, sources []File) error {
	one := Builder{scope: scope, entries: []patch.Entry{e}, bodies: [][]byte{body}}
	var pack bytes.Buffer
	sum, err := one.Write(&pack)
	if err != nil {
		return err
	}
	opened, err := patch.Open(bytes.NewReader(pack.Bytes()), int64(pack.Len()), sum)
	if err != nil {
		return err
	}
	found, err := opened.Find(e.Recipe, e.Path, e.Input)
	if err != nil {
		return err
	}
	_, err = found.Apply(ctx, fileSource(sources), io.Discard)
	return err
}

// Index is what the pack will say, in its order.
func (b *Builder) Index() patch.Index {
	index, _ := b.layout()
	return index
}

func (b *Builder) layout() (patch.Index, [][]byte) {
	order := make([]int, len(b.entries))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return patch.Less(b.entries[order[i]], b.entries[order[j]]) })
	index := patch.Index{Scope: b.scope, Patches: make([]patch.Entry, len(order))}
	bodies := make([][]byte, len(order))
	for i, o := range order {
		index.Patches[i], bodies[i] = b.entries[o], b.bodies[o]
		if b.entries[o].Body != nil {
			body := *b.entries[o].Body
			index.Patches[i].Body = &body
		}
	}
	// The offsets of the bodies depend on the length of the index, which holds them: lay out until it settles.
	length := 0
	for range 8 {
		at := int64(patch.HeaderSize + length)
		for i := range index.Patches {
			if body := index.Patches[i].Body; body != nil {
				body.Offset = at
				at += body.Length
			}
		}
		raw, _ := patch.MarshalIndex(index)
		if len(raw) == length {
			break
		}
		length = len(raw)
	}
	return index, bodies
}

// Write writes the pack and gives its sha256. The same patches give the same bytes, in whatever order they were added.
func (b *Builder) Write(w io.Writer) (string, error) {
	index, bodies := b.layout()
	raw, err := patch.MarshalIndex(index)
	if err != nil {
		return "", err
	}
	if len(raw) > patch.MaxIndex || len(index.Patches) > patch.MaxEntries {
		return "", errors.New("the pack's index is larger than a pack's index may be")
	}
	head := make([]byte, patch.HeaderSize)
	copy(head, patch.Magic)
	binary.BigEndian.PutUint32(head[8:], patch.Version)
	binary.BigEndian.PutUint32(head[12:], uint32(len(raw)))
	h := sha256.New()
	out := io.MultiWriter(w, h)
	for _, part := range append([][]byte{head, raw}, bodies...) {
		if _, err := out.Write(part); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
