package bundle

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/blake2b"
	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const (
	Format       = "ssdstream1"
	DefaultChunk = 256 * 1024
	DefaultSeg   = 2 << 30
	entrySize    = 64
	FinishFile   = "FINISH.json"
)

// Options configures Write when packaging a raw disk image file into an ssdstream1 bundle folder.
type Options struct {
	Name          string
	Model         string
	MacOSVersion  string
	MacOSBuild    string
	OCLPVersion   string
	Finish        []byte // FINISH.json bytes, optional
	ChunkSize     int64  // default DefaultChunk (256 KiB)
	SegmentSize   int64  // default DefaultSeg (2 GiB)
	SectorSize    int64  // default 512
	VerifyOnWrite bool   // read back and verify each closed stream segment from disk in-flight before rename
}

// Write packages a raw disk image file IMAGE into a new ssdstream1 bundle folder OUT, matching
// src/installer/ssdimg/streamfile.py export_image under Python 3.14 (zstd level 3 frames, BLAKE2b-160 chunk hashes).
func Write(ctx context.Context, rep *work.Report, imagePath, outDir string, opts Options) error {
	chunkSize := opts.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultChunk
	}
	segLimit := opts.SegmentSize
	if segLimit <= 0 {
		segLimit = DefaultSeg
	}
	sector := opts.SectorSize
	if sector <= 0 {
		sector = defaultSector
	}
	if _, err := os.Lstat(outDir); err == nil {
		return fmt.Errorf("%s exists", outDir)
	}
	img, err := os.Open(imagePath)
	if err != nil {
		return err
	}
	defer img.Close()
	st, err := img.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	read := func(off, n int64) ([]byte, error) {
		if off < 0 || n < 0 || off+n > size {
			return nil, fmt.Errorf("read %d+%d out of image bounds %d", off, n, size)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(io.NewSectionReader(img, off, n), buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	g, keep, err := keepRanges(read, size, sector)
	if err != nil {
		return err
	}
	if int64(g.entriesLBA+g.entriesSectors())*sector > chunkSize {
		return errors.New("primary GPT does not fit in chunk 0")
	}
	present := chunkIndices(keep, size, chunkSize)
	nchunks := (size + chunkSize - 1) / chunkSize
	tailIdx := int64(-1)
	if size%chunkSize != 0 {
		cand := nchunks - 1
		if slices.Contains(present, cand) {
			tailIdx = cand
		}
	}
	zeroBuf := make([]byte, chunkSize)
	zeroHash := blake2b160(zeroBuf)
	// Level 3, as the image store and Python's bundles. No frame checksum: each chunk's BLAKE2b-160 is in the index.
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderCRC(false),
		zstd.WithEncoderConcurrency(runtime.GOMAXPROCS(0)))
	if err != nil {
		return err
	}
	defer enc.Close()
	bufs := sync.Pool{New: func() any { return make([]byte, chunkSize) }}

	tmp := outDir + ".partial"
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(tmp)
		}
	}()

	var (
		verifyGroup  *errgroup.Group
		verifyCtx    context.Context
		cancelVerify context.CancelFunc
		segEntries   []segEntry
	)
	if opts.VerifyOnWrite {
		var baseCtx context.Context
		baseCtx, cancelVerify = context.WithCancel(ctx)
		verifyGroup, verifyCtx = errgroup.WithContext(baseCtx)
		verifyGroup.SetLimit(1) // verify one closed segment at a time alongside the active encoder
		defer func() {
			cancelVerify()
			_ = verifyGroup.Wait()
		}()
	}
	queueVerify := func(segPath string, entries []segEntry) {
		if verifyGroup == nil || len(entries) == 0 {
			return
		}
		verifyGroup.Go(func() error {
			return checkSegment(verifyCtx, segPath, entries, chunkSize)
		})
	}

	idxFile, err := os.OpenFile(filepath.Join(tmp, "index.bin"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	idxBuf := bufio.NewWriterSize(idxFile, 1<<20)
	var segFile *os.File
	segBuf := bufio.NewWriterSize(nil, 4<<20)
	defer func() {
		if idxFile != nil {
			_ = idxFile.Close()
		}
		if segFile != nil {
			_ = segFile.Close()
		}
	}()

	if rep != nil {
		rep.Phase("packaging", int64(len(present))*chunkSize)
	}
	segNo := -1
	segPos := segLimit
	var dataBytes, wireBytes, dataFrames int64
	var entry [entrySize]byte

	// A chunk is read, hashed and compressed on any core; the stream and the index take them in order. A partial last
	// chunk is hashed and compressed zero-padded, as the image store keeps it; the agent writes its first wlen bytes.
	type packed struct {
		h    [20]byte
		blob []byte
	}
	pack := func(k int) (packed, error) {
		off := present[k] * chunkSize
		buf := bufs.Get().([]byte)
		defer bufs.Put(buf)
		clear(buf)
		if _, err := img.ReadAt(buf[:min(chunkSize, size-off)], off); err != nil {
			return packed{}, err
		}
		if bytes.Equal(buf, zeroBuf) {
			return packed{}, nil
		}
		return packed{blake2b160(buf), enc.EncodeAll(buf, make([]byte, 0, chunkSize/2))}, nil
	}
	err = inOrder(ctx, len(present), pack, func(k int, p packed) error {
		off := present[k] * chunkSize
		wlen := min(chunkSize, size-off)
		kind, h := byte('Z'), zeroHash
		hdr := make([]byte, 13, 37)
		if p.blob != nil {
			kind, h = 'D', p.h
			hdr = binary.LittleEndian.AppendUint32(append(hdr, h[:]...), uint32(len(p.blob)))
			dataFrames++
		}
		hdr[0] = kind
		binary.LittleEndian.PutUint64(hdr[1:9], uint64(off))
		binary.LittleEndian.PutUint32(hdr[9:13], uint32(wlen))
		n := int64(len(hdr) + len(p.blob))
		if segPos+n > segLimit {
			if segFile != nil {
				closedPath := segFile.Name()
				if err := segBuf.Flush(); err != nil {
					return err
				}
				if err := segFile.Close(); err != nil {
					return err
				}
				segFile = nil
				queueVerify(closedPath, segEntries)
				segEntries = nil
			}
			segNo++
			f, err := os.OpenFile(filepath.Join(tmp, fmt.Sprintf("stream.%03d", segNo)), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
			if err != nil {
				segFile = nil
				return err
			}
			segFile, segPos = f, 0
			segBuf.Reset(f)
		}
		clear(entry[:])
		entry[0] = kind
		binary.LittleEndian.PutUint16(entry[2:4], uint16(segNo))
		binary.LittleEndian.PutUint64(entry[8:16], uint64(segPos))
		binary.LittleEndian.PutUint64(entry[16:24], uint64(off))
		binary.LittleEndian.PutUint32(entry[24:28], uint32(wlen))
		binary.LittleEndian.PutUint32(entry[28:32], uint32(len(p.blob)))
		copy(entry[32:52], h[:])
		if _, err := idxBuf.Write(entry[:]); err != nil {
			return err
		}
		if opts.VerifyOnWrite {
			segEntries = append(segEntries, segEntry{frame: k, entry: entry})
		}
		if _, err := segBuf.Write(hdr); err != nil {
			return err
		}
		if _, err := segBuf.Write(p.blob); err != nil {
			return err
		}
		segPos += n
		dataBytes += wlen
		wireBytes += n
		if rep != nil {
			rep.Add(chunkSize)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if segFile != nil {
		closedPath := segFile.Name()
		if err := segBuf.Flush(); err != nil {
			return err
		}
		if err := segFile.Close(); err != nil {
			return err
		}
		segFile = nil
		queueVerify(closedPath, segEntries)
		segEntries = nil
	}
	if err := idxBuf.Flush(); err != nil {
		return err
	}
	if err := idxFile.Close(); err != nil {
		return err
	}
	idxFile = nil

	head, err := read(0, chunkSize)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, "head.bin"), head, 0o644); err != nil {
		return err
	}
	if tailIdx >= 0 {
		tail, err := read(tailIdx*chunkSize, size-tailIdx*chunkSize)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, "tail.bin"), tail, 0o644); err != nil {
			return err
		}
	}
	if len(opts.Finish) > 0 {
		if err := os.WriteFile(filepath.Join(tmp, FinishFile), opts.Finish, 0o644); err != nil {
			return err
		}
	}
	name := opts.Name
	if name == "" {
		name = filepath.Base(outDir)
	}
	kv := [][2]string{
		{"format", Format},
		{"name", name},
		{"rev", "image"},
		{"commit", "none"},
		{"size", strconv.FormatInt(size, 10)},
		{"chunk_size", strconv.FormatInt(chunkSize, 10)},
		{"sector_size", strconv.FormatInt(sector, 10)},
		{"frames", strconv.Itoa(len(present))},
		{"data_frames", strconv.FormatInt(dataFrames, 10)},
		{"data_bytes", strconv.FormatInt(dataBytes, 10)},
		{"stream_bytes", strconv.FormatInt(wireBytes, 10)},
		{"segments", strconv.Itoa(segNo + 1)},
		{"tail_index", strconv.FormatInt(tailIdx, 10)},
		{"gpt_disk_guid", g.guidString()},
		{"min_target_size", strconv.FormatUint(g.minDiskSectors(1)*uint64(sector), 10)},
		{"compression", "zstd"},
	}
	for _, pair := range [][2]string{
		{"model", opts.Model},
		{"macos_version", opts.MacOSVersion},
		{"macos_build", opts.MacOSBuild},
		{"oclp_version", opts.OCLPVersion},
	} {
		if pair[1] != "" {
			kv = append(kv, pair)
		}
	}
	kv = append(kv, [2]string{"created", time.Now().UTC().Format("2006-01-02T15:04:05Z")})
	for _, fn := range []string{"index.bin", "head.bin", "tail.bin", FinishFile} {
		p := filepath.Join(tmp, fn)
		b, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		sum := sha256.Sum256(b)
		kv = append(kv, [2]string{"sha256." + fn, hex.EncodeToString(sum[:])})
	}
	var imgText strings.Builder
	for _, pair := range kv {
		imgText.WriteString(pair[0])
		imgText.WriteByte('=')
		imgText.WriteString(pair[1])
		imgText.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(tmp, "IMAGE"), []byte(imgText.String()), 0o644); err != nil {
		return err
	}
	if verifyGroup != nil {
		if err := verifyGroup.Wait(); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, outDir); err != nil {
		return err
	}
	ok = true
	return nil
}

// ReadImage parses DIR/IMAGE and verifies format=ssdstream1.
func ReadImage(dir string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "IMAGE"))
	if err != nil {
		return nil, err
	}
	kv := map[string]string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), "="); ok {
			kv[k] = v
		}
	}
	if kv["format"] != Format {
		return nil, fmt.Errorf("%s: not a %s bundle", dir, Format)
	}
	return kv, nil
}

type segEntry struct {
	frame int
	entry [entrySize]byte
}

func checkMetadata(dir string) (map[string]string, []byte, int64, error) {
	kv, err := ReadImage(dir)
	if err != nil {
		return nil, nil, 0, err
	}
	for k, want := range kv {
		fn, ok := strings.CutPrefix(k, "sha256.")
		if !ok {
			continue
		}
		if strings.Contains(fn, "/") || fn == ".." || fn == "." {
			return nil, nil, 0, fmt.Errorf("invalid sha256 file name %q", fn)
		}
		b, err := os.ReadFile(filepath.Join(dir, fn))
		if err != nil {
			return nil, nil, 0, fmt.Errorf("%s: %w", fn, err)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != want {
			return nil, nil, 0, fmt.Errorf("%s: sha256 mismatch", fn)
		}
	}
	idx, err := os.ReadFile(filepath.Join(dir, "index.bin"))
	if err != nil {
		return nil, nil, 0, err
	}
	if len(idx)%entrySize != 0 {
		return nil, nil, 0, errors.New("index.bin size is not a multiple of 64 bytes")
	}
	n := len(idx) / entrySize
	wantFrames, err := strconv.Atoi(kv["frames"])
	if err != nil || n != wantFrames {
		return nil, nil, 0, fmt.Errorf("index has %d entries, IMAGE says %s", n, kv["frames"])
	}
	chunkSize, err := strconv.ParseInt(kv["chunk_size"], 10, 64)
	if err != nil || chunkSize <= 0 {
		return nil, nil, 0, fmt.Errorf("IMAGE chunk_size %q is not a size", kv["chunk_size"])
	}
	if segStr := kv["segments"]; segStr != "" {
		segs, err := strconv.Atoi(segStr)
		if err != nil || segs < 0 {
			return nil, nil, 0, fmt.Errorf("IMAGE segments %q is not a count", segStr)
		}
		for s := range segs {
			name := fmt.Sprintf("stream.%03d", s)
			st, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				return nil, nil, 0, fmt.Errorf("%s: %w", name, err)
			}
			if !st.Mode().IsRegular() {
				return nil, nil, 0, fmt.Errorf("%s: not a regular file", name)
			}
		}
	}
	return kv, idx, chunkSize, nil
}

// CheckMetadata verifies IMAGE, every sha256.* file, index.bin geometry, and stream segment presence.
// Use after Write with VerifyOnWrite=true, which already verified every stream frame from disk.
func CheckMetadata(ctx context.Context, rep *work.Report, dir string) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if rep != nil {
		rep.Phase("checking metadata", 0)
	}
	_, _, _, err := checkMetadata(dir)
	return err
}

func checkFrame(k int, ent []byte, f *os.File, dec *zstd.Decoder, chunkSize int64) (int64, error) {
	kind, wantHash := ent[0], ent[32:52]
	spos := int64(binary.LittleEndian.Uint64(ent[8:16]))
	off := binary.LittleEndian.Uint64(ent[16:24])
	wlen := binary.LittleEndian.Uint32(ent[24:28])
	clen := binary.LittleEndian.Uint32(ent[28:32])
	switch kind {
	case 'D':
		if int64(clen) > 2*chunkSize {
			return 0, fmt.Errorf("frame %d (offset %d): %d bytes for a chunk of %d", k, off, clen, chunkSize)
		}
		buf := make([]byte, 37+int(clen))
		if _, err := f.ReadAt(buf, spos); err != nil {
			return 0, fmt.Errorf("frame %d: %w", k, err)
		}
		if buf[0] != 'D' || binary.LittleEndian.Uint64(buf[1:9]) != off || binary.LittleEndian.Uint32(buf[9:13]) != wlen ||
			!bytes.Equal(buf[13:33], wantHash) || binary.LittleEndian.Uint32(buf[33:37]) != clen {
			return 0, fmt.Errorf("frame %d (offset %d): header differs from the index", k, off)
		}
		// ssdpush-agent decodes into a chunk-sized buffer by the frame's content size: a frame without one, or larger
		// than a chunk, or shorter than what is written, is refused there and here.
		var zh zstd.Header
		if err := zh.Decode(buf[37:]); err != nil || !zh.HasFCS || zh.FrameContentSize > uint64(chunkSize) ||
			zh.FrameContentSize < uint64(wlen) {
			return 0, fmt.Errorf("frame %d (offset %d): not a zstd frame of one chunk with its size", k, off)
		}
		raw, err := dec.DecodeAll(buf[37:], make([]byte, 0, zh.FrameContentSize))
		if err != nil {
			return 0, fmt.Errorf("frame %d (offset %d): %w", k, off, err)
		}
		if got := blake2b160(raw); !bytes.Equal(got[:], wantHash) {
			return 0, fmt.Errorf("frame %d (offset %d): content differs from the index", k, off)
		}
	case 'Z':
		var hdr [13]byte
		if _, err := f.ReadAt(hdr[:], spos); err != nil {
			return 0, fmt.Errorf("frame %d: %w", k, err)
		}
		if hdr[0] != 'Z' || binary.LittleEndian.Uint64(hdr[1:9]) != off || binary.LittleEndian.Uint32(hdr[9:13]) != wlen {
			return 0, fmt.Errorf("frame %d: zero frame header differs from the index", k)
		}
	default:
		return 0, fmt.Errorf("frame %d: unknown type %q", k, kind)
	}
	return int64(wlen), nil
}

func checkSegment(ctx context.Context, segPath string, entries []segEntry, chunkSize int64) error {
	f, err := os.Open(segPath)
	if err != nil {
		return err
	}
	defer f.Close()
	workers := min(runtime.GOMAXPROCS(0), 4)
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(workers), zstd.WithDecoderMaxMemory(uint64(chunkSize)))
	if err != nil {
		return err
	}
	defer dec.Close()
	return inOrderWith(ctx, workers, len(entries), func(i int) (int64, error) {
		e := entries[i]
		return checkFrame(e.frame, e.entry[:], f, dec, chunkSize)
	}, func(int, int64) error { return nil })
}

// Check verifies every part of an ssdstream1 bundle: every sha256.* file, index.bin geometry,
// every frame header against index.bin, and the BLAKE2b-160 hash of every unpacked data chunk.
func Check(ctx context.Context, rep *work.Report, dir string) error {
	kv, idx, chunkSize, err := checkMetadata(dir)
	if err != nil {
		return err
	}
	n := len(idx) / entrySize
	totalBytes, _ := strconv.ParseInt(kv["data_bytes"], 10, 64)
	if rep != nil {
		rep.Phase("checking", totalBytes)
	}
	var mu sync.Mutex
	segs := map[uint16]*os.File{}
	defer func() {
		for _, f := range segs {
			_ = f.Close()
		}
	}()
	openSeg := func(seg uint16) (*os.File, error) {
		mu.Lock()
		defer mu.Unlock()
		if f, ok := segs[seg]; ok {
			return f, nil
		}
		f, err := os.Open(filepath.Join(dir, fmt.Sprintf("stream.%03d", seg)))
		if err != nil {
			return nil, err
		}
		segs[seg] = f
		return f, nil
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(runtime.GOMAXPROCS(0)), zstd.WithDecoderMaxMemory(uint64(chunkSize)))
	if err != nil {
		return err
	}
	defer dec.Close()
	// Each frame is read and checked on any core, in order of the index: the first frame that is wrong is the one named.
	check := func(k int) (int64, error) {
		ent := idx[k*entrySize : (k+1)*entrySize]
		f, err := openSeg(binary.LittleEndian.Uint16(ent[2:4]))
		if err != nil {
			return 0, err
		}
		return checkFrame(k, ent, f, dec, chunkSize)
	}
	return inOrder(ctx, n, check, func(_ int, wlen int64) error {
		if rep != nil {
			rep.Add(wlen)
		}
		return nil
	})
}

// inOrder runs do(k) for every k in [0, n) on all cores and hands each result to use in order of k, on the caller's
// goroutine. The first error, or the end of CTX, stops it; it returns only after every do has returned.
func inOrder[T any](ctx context.Context, n int, do func(k int) (T, error), use func(k int, v T) error) error {
	return inOrderWith(ctx, runtime.GOMAXPROCS(0), n, do, use)
}

func inOrderWith[T any](ctx context.Context, workers, n int, do func(k int) (T, error), use func(k int, v T) error) error {
	if workers < 1 {
		workers = 1
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type slot struct {
		k    int
		v    T
		err  error
		done chan struct{}
	}
	jobs, order := make(chan *slot, workers), make(chan *slot, 4*workers)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() {
		defer close(jobs)
		defer close(order)
		for k := range n {
			s := &slot{k: k, done: make(chan struct{})}
			select {
			case order <- s:
			case <-ctx.Done():
				return
			}
			select {
			case jobs <- s:
			case <-ctx.Done():
				return
			}
		}
	})
	for range workers {
		wg.Go(func() {
			for s := range jobs {
				if ctx.Err() == nil {
					s.v, s.err = do(s.k)
				}
				close(s.done)
			}
		})
	}
	for s := range order {
		select {
		case <-s.done:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		if s.err != nil {
			return s.err
		}
		if err := use(s.k, s.v); err != nil {
			return err
		}
	}
	return context.Cause(ctx)
}

type byteRange struct{ off, length int64 }

func keepRanges(read readerFunc, size, sector int64) (*gptTable, []byteRange, error) {
	g, err := parseGPT(read, sector)
	if err != nil {
		return nil, nil, err
	}
	keep := []byteRange{
		{0, int64(g.firstUsable) * sector},
		{int64(g.altLBA-g.entriesSectors()) * sector, size},
	}
	for _, p := range g.partitions {
		off, psize := p.offset(sector), p.size(sector)
		if p.partType == typeAPFS {
			if ranges, bs, err := readAPFSAllocation(read, off, psize); err == nil {
				for _, r := range ranges {
					keep = append(keep, byteRange{off + r.start*bs, r.count * bs})
				}
				continue
			}
		}
		keep = append(keep, byteRange{off, psize})
	}
	return g, keep, nil
}

func chunkIndices(keep []byteRange, size, cs int64) []int64 {
	seen := map[int64]bool{}
	for _, r := range keep {
		if r.length <= 0 {
			continue
		}
		s := max(r.off, 0)
		e := min(r.off+r.length, size)
		if s >= e {
			continue
		}
		for i := s / cs; i <= (e-1)/cs; i++ {
			seen[i] = true
		}
	}
	out := make([]int64, 0, len(seen))
	for i := range seen {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

func blake2b160(data []byte) [20]byte {
	h, err := blake2b.New(20, nil)
	if err != nil {
		panic(err)
	}
	_, _ = h.Write(data)
	var out [20]byte
	copy(out[:], h.Sum(nil))
	return out
}
