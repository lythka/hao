package make

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/bits"
	"os"

	"golang.org/x/sys/unix"
)

// Diff finds how TARGET is put together from pieces of SOURCES and bytes of its own: explicit copies and inserts, in
// the order of the target. It is the splice "found by itself", for changes another program made.
//
// Every SEED bytes of the sources at each STEP-th offset are put in a table, the target is walked byte by byte, and a
// place whose SEED bytes are in the table (or that goes on where the copy before it would have) is grown in both
// directions as far as the bytes are equal. The table has a fixed most (DiffOptions.Table), whatever the sources' size:
// larger sources are sampled at a larger step and so lose only matches shorter than SEED+STEP. The sources and the
// target themselves are best given as mapped files (MapFile), which the system pages in and out as it likes.

// DiffOptions tune Diff. The zero value is what hao uses.
type DiffOptions struct {
	Seed  int // bytes that must be equal to begin a match: 8 to 16 (default 16)
	Min   int // the shortest copy worth an operation (default 24)
	Table int // the most table entries (default 1<<24, 128 MB)
}

func (o DiffOptions) withDefaults() DiffOptions {
	if o.Seed == 0 {
		o.Seed = 16
	}
	o.Seed = max(8, min(16, o.Seed))
	if o.Min == 0 {
		o.Min = 24
	}
	o.Min = max(o.Min, o.Seed)
	if o.Table == 0 {
		o.Table = 1 << 24
	}
	return o
}

func seedHash(b []byte, seed int) uint64 {
	x := binary.LittleEndian.Uint64(b) * 0x9E3779B185EBCA87
	y := binary.LittleEndian.Uint64(b[seed-8:]) * 0xC2B2AE3D27D4EB4F
	h := bits.RotateLeft64(x, 31) ^ y
	return h ^ h>>29
}

// matchForward is how many bytes of A and B are equal from their starts.
func matchForward(a, b []byte) int {
	n := min(len(a), len(b))
	i := 0
	for ; i+8 <= n; i += 8 {
		if x := binary.LittleEndian.Uint64(a[i:]) ^ binary.LittleEndian.Uint64(b[i:]); x != 0 {
			return i + bits.TrailingZeros64(x)/8
		}
	}
	for ; i < n && a[i] == b[i]; i++ {
	}
	return i
}

// Diff gives the pieces of TARGET, all with reason 0. Bytes of the target's own are pieces with Source -1.
func Diff(ctx context.Context, sources [][]byte, target []byte, opt DiffOptions) ([]Piece, error) {
	opt = opt.withDefaults()
	seed := opt.Seed
	var total int
	starts := make([]int, len(sources)) // where each source begins in the row of all of them
	for i, s := range sources {
		starts[i] = total
		total += len(s)
	}
	step := max(1, (total+opt.Table-1)/opt.Table)
	if total/step >= 1<<32-2 {
		return nil, fmt.Errorf("the sources are too large for the table")
	}
	slots := 1 << 10
	for slots < 2*(total/step+1) {
		slots <<= 1
	}
	table := make([]uint32, slots) // entry: 1 + (offset in the row of sources)/step; 0 is empty
	mask := uint64(slots - 1)
	for i, s := range sources {
		for off := (step - starts[i]%step) % step; off+seed <= len(s); off += step {
			if off&0xfffff == 0 && ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			slot := seedHash(s[off:], seed) & mask
			if table[slot] == 0 { // the first place wins, so the same input gives the same pieces
				table[slot] = uint32((starts[i]+off)/step) + 1
			}
		}
	}
	locate := func(global int) (src, off int) {
		src = len(sources) - 1
		for src > 0 && starts[src] > global {
			src--
		}
		return src, global - starts[src]
	}
	var pieces []Piece
	emit := func(source int, offset, length int) {
		if length == 0 {
			return
		}
		if n := len(pieces); n > 0 && pieces[n-1].Source == source &&
			(source < 0 || pieces[n-1].Offset+pieces[n-1].Length == int64(offset)) {
			pieces[n-1].Length += int64(length)
			return
		}
		pieces = append(pieces, Piece{Source: source, Offset: int64(offset), Length: int64(length)})
	}
	pending := 0                // target[pending:t] has no piece yet
	lastSrc, lastDelta := -1, 0 // the copy before: source offset minus target offset
	t := 0
	for t+seed <= len(target) {
		if t&0xfffff == 0 && ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		bestSrc, bestOff, bestLen := -1, 0, 0
		try := func(src, off int) {
			s := sources[src]
			if off < 0 || off+seed > len(s) || !bytes.Equal(s[off:off+8], target[t:t+8]) {
				return
			}
			if n := matchForward(s[off:], target[t:]); n > bestLen {
				bestSrc, bestOff, bestLen = src, off, n
			}
		}
		if lastSrc >= 0 {
			try(lastSrc, t+lastDelta)
		}
		if e := table[seedHash(target[t:], seed)&mask]; e != 0 {
			src, off := locate(int(e-1) * step)
			if src != bestSrc || off != bestOff {
				try(src, off)
			}
		}
		if bestLen < seed {
			t++
			continue
		}
		// Grow backwards into what has no piece yet.
		s := sources[bestSrc]
		back := 0
		for t-back > pending && bestOff-back > 0 && s[bestOff-back-1] == target[t-back-1] {
			back++
		}
		if bestLen+back < opt.Min {
			t++
			continue
		}
		emit(-1, 0, t-back-pending)
		emit(bestSrc, bestOff-back, bestLen+back)
		lastSrc, lastDelta = bestSrc, bestOff-t
		t += bestLen
		pending = t
	}
	emit(-1, 0, len(target)-pending)
	return pieces, nil
}

// Totals are the bytes copied and inserted by PIECES.
func Totals(pieces []Piece) (copied, inserted int64) {
	for _, p := range pieces {
		if p.Source < 0 {
			inserted += p.Length
		} else {
			copied += p.Length
		}
	}
	return copied, inserted
}

// MapFile maps a file read-only. An empty file is an empty slice. Call the function it gives when done.
func MapFile(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() == 0 {
		return []byte{}, func() error { return nil }, nil
	}
	data, err := unix.Mmap(int(f.Fd()), 0, int(st.Size()), unix.PROT_READ, unix.MAP_PRIVATE)
	if err != nil {
		return nil, nil, err
	}
	return data, func() error { return unix.Munmap(data) }, nil
}

// DiffMetallib is Diff for now; a splitter by entry comes with the measurements.
func DiffMetallib(ctx context.Context, sources [][]byte, target []byte, opt DiffOptions) ([]Piece, error) {
	return Diff(ctx, sources, target, opt)
}
