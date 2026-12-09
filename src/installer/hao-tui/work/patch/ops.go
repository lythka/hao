package patch

import (
	"bufio"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The operations of a body, once inflated. A number is a varint in its shortest form.
//
//	OpCopy   source, offset, length   LENGTH bytes of a source. The offset is counted from where the copy before it
//	                                  from the same source ended, and may be negative (zigzag).
//	OpInsert length, bytes            LENGTH bytes that follow
//	OpGroup  index                    the pieces that follow belong to this reason; a body begins in reason 0
//
// Pieces come in the order of the output, so there is no gap and no overlap to check for: the output is what was written.
const (
	OpCopy   = 1
	OpInsert = 2
	OpGroup  = 3
)

// chunk is how much is read or written at a time, and so how often a stopped job is noticed.
const chunk = 256 << 10

// Piece is one operation, as Pieces reports it.
type Piece struct {
	Group  int   // index into the entry's reasons
	At     int64 // where it is in the output
	Length int64
	Copy   bool
	Source int   // for a copy: index into the entry's sources
	Offset int64 // for a copy: where it is in that source
}

// errBody marks an error of the pack, as against one of a source or the writer.
type errBody struct{ error }

func badBody(format string, a ...any) error { return errBody{fmt.Errorf(format, a...)} }

// uvarint reads a number in its shortest form.
func uvarint(r io.ByteReader) (uint64, error) {
	var x uint64
	for shift := uint(0); shift < 64; shift += 7 {
		b, err := r.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if shift == 63 && b > 1 {
			break
		}
		x |= uint64(b&0x7f) << shift
		if b < 0x80 {
			if b == 0 && shift > 0 {
				return 0, errors.New("a number is not in its shortest form")
			}
			return x, nil
		}
	}
	return 0, errors.New("a number is too large")
}

// tally is what one reason's pieces came to.
type tally struct{ pieces, copied, inserted int64 }

// walk reads the operations of E from BODY, which holds exactly the inflated bytes, checks every number against the
// entry, and hands each piece to PIECE. For an insert DATA holds the bytes; PIECE must read all of them. At the end the
// counts must be the ones the entry gives.
func walk(ctx context.Context, e *Entry, body io.Reader, piece func(p Piece, data io.Reader) error) error {
	r := bufio.NewReaderSize(body, 64<<10)
	cursor := make([]int64, len(e.Sources)) // at most MaxSources
	sums := make([]tally, len(e.Groups))    // at most MaxGroups
	var at int64
	group, fresh := 0, false
	for n := 0; ; n++ {
		if n&1023 == 0 && ctx.Err() != nil {
			return context.Cause(ctx)
		}
		op, err := r.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return badBody("its operations cannot be read: %v", err)
		}
		switch op {
		case OpGroup:
			g, err := uvarint(r)
			if err != nil || g >= uint64(len(e.Groups)) || int(g) == group || fresh {
				return badBody("operation %d names a reason that is not there, or names one for nothing", n)
			}
			group, fresh = int(g), true
			continue
		case OpCopy:
			s, err := uvarint(r)
			if err != nil || s >= uint64(len(e.Sources)) {
				return badBody("operation %d copies from a source that is not there", n)
			}
			z, err1 := uvarint(r)
			l, err2 := uvarint(r)
			size := e.Sources[s].Size
			if err1 != nil || err2 != nil || l == 0 || l > uint64(size) {
				return badBody("operation %d copies a length its source does not have", n)
			}
			off, length := cursor[s], int64(l)
			if d := z >> 1; z&1 == 0 {
				if d > uint64(size-off) {
					return badBody("operation %d copies from past the end of its source", n)
				}
				off += int64(d)
			} else {
				if d >= uint64(off) { // -(d+1)
					return badBody("operation %d copies from before the start of its source", n)
				}
				if e.Kind == KindBytes {
					return badBody("operation %d moves bytes backwards, which a bytes patch never does", n)
				}
				off -= int64(d) + 1
			}
			if length > size-off || length > e.Output.Size-at {
				return badBody("operation %d copies past the end of its source or of the output", n)
			}
			if err := piece(Piece{Group: group, At: at, Length: length, Copy: true, Source: int(s), Offset: off}, nil); err != nil {
				return err
			}
			cursor[s] = off + length
			at += length
			sums[group].pieces++
			sums[group].copied += length
		case OpInsert:
			l, err := uvarint(r)
			if err != nil || l == 0 || l > uint64(e.Output.Size-at) {
				return badBody("operation %d inserts more than the output has left", n)
			}
			length := int64(l)
			data := &io.LimitedReader{R: r, N: length}
			if err := piece(Piece{Group: group, At: at, Length: length}, data); err != nil {
				return err
			}
			if data.N != 0 {
				return badBody("operation %d: its bytes end early", n)
			}
			at += length
			sums[group].pieces++
			sums[group].inserted += length
		default:
			return badBody("operation %d is not one hao knows", n)
		}
		fresh = false
	}
	if fresh {
		return badBody("the last operation names a reason for nothing")
	}
	if at != e.Output.Size {
		return badBody("its operations make %d bytes, not the %d of the output", at, e.Output.Size)
	}
	for i, g := range e.Groups {
		if sums[i] != (tally{g.Pieces, g.Copied, g.Inserted}) {
			return badBody("reason %.40q has other pieces than the index says", g.ID)
		}
	}
	return nil
}

// body gives the inflated operations of P after checking the stored bytes against their sha256. It ends, with an
// error, where the inflated bytes are more or fewer than the index says.
func (p *Patch) body(ctx context.Context) (io.Reader, error) {
	b := p.entry.Body
	got, err := work.HashAt(ctx, p.pack.r, b.Offset, b.Length, nil)
	if err != nil {
		return nil, err
	}
	if got != b.SHA256 {
		return nil, badBody("its operations have sha256 %s, not %s", got, b.SHA256)
	}
	return &exact{r: flate.NewReader(io.NewSectionReader(p.pack.r, b.Offset, b.Length)), left: b.Size}, nil
}

// exact reads LEFT bytes of R and is an error where R has more or fewer.
type exact struct {
	r    io.Reader
	left int64
}

func (x *exact) Read(b []byte) (int, error) {
	if x.left == 0 {
		var one [1]byte
		if n, _ := x.r.Read(one[:]); n != 0 {
			return 0, badBody("its operations are longer than the index says")
		}
		return 0, io.EOF
	}
	if int64(len(b)) > x.left {
		b = b[:x.left]
	}
	n, err := x.r.Read(b)
	x.left -= int64(n)
	if err == io.EOF && x.left > 0 {
		return n, badBody("its operations are shorter than the index says")
	}
	if err != nil && err != io.EOF {
		return n, badBody("its operations cannot be inflated: %v", err)
	}
	return n, nil
}

// Pieces hands every piece of a bytes or splice patch to FN, in the order of the output, without reading a source.
func (p *Patch) Pieces(ctx context.Context, fn func(Piece) error) error {
	e := &p.entry
	if e.Kind == KindFile {
		return fn(Piece{Length: e.Output.Size, Copy: true})
	}
	if e.Kind != KindBytes && e.Kind != KindSplice {
		return nil
	}
	body, err := p.body(ctx)
	if err != nil {
		return p.stop(err)
	}
	return p.stop(walk(ctx, e, body, func(pc Piece, data io.Reader) error {
		if data != nil {
			if _, err := io.Copy(io.Discard, data); err != nil {
				return err
			}
		}
		return fn(pc)
	}))
}
