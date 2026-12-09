package bundle

import (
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
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/blake2b"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const (
	Format        = "ssdstream1"
	DefaultChunk  = 256 * 1024
	DefaultSeg    = 2 << 30
	entrySize     = 64
	rawBlockLimit = 128 << 10 // zstd's maximum block size
	FinishFile    = "FINISH.json"
)

// Options configures Write when packaging a raw disk image file into an ssdstream1 bundle folder.
type Options struct {
	Name         string
	Model        string
	MacOSVersion string
	MacOSBuild   string
	OCLPVersion  string
	Finish       []byte // FINISH.json bytes, optional
	ChunkSize    int64  // default DefaultChunk (256 KiB)
	SegmentSize  int64  // default DefaultSeg (2 GiB)
	SectorSize   int64  // default 512
}

// Write packages a raw disk image file IMAGE into a new ssdstream1 bundle folder OUT, matching
// src/installer/ssdimg/streamfile.py export_image (RFC 8878 raw/RLE zstd frames, BLAKE2b-160 chunk hashes).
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

	idxFile, err := os.OpenFile(filepath.Join(tmp, "index.bin"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	var segFile *os.File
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
	chunkBuf := make([]byte, chunkSize)
	var entry [entrySize]byte

	for _, i := range present {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		off := i * chunkSize
		wlen := min(chunkSize, size-off)
		clear(chunkBuf)
		if _, err := io.ReadFull(io.NewSectionReader(img, off, wlen), chunkBuf[:wlen]); err != nil {
			return err
		}
		isZero := bytes.Equal(chunkBuf, zeroBuf)
		var kind byte
		var h [20]byte
		var blob []byte
		var frame []byte
		if !isZero {
			kind = 'D'
			h = blake2b160(chunkBuf)
			blob = rawZstdFrame(chunkBuf)
			frame = make([]byte, 1+36+len(blob))
			frame[0] = 'D'
			binary.LittleEndian.PutUint64(frame[1:9], uint64(off))
			binary.LittleEndian.PutUint32(frame[9:13], uint32(wlen))
			copy(frame[13:33], h[:])
			binary.LittleEndian.PutUint32(frame[33:37], uint32(len(blob)))
			copy(frame[37:], blob)
			dataFrames++
		} else {
			kind = 'Z'
			h = zeroHash
			frame = make([]byte, 1+12)
			frame[0] = 'Z'
			binary.LittleEndian.PutUint64(frame[1:9], uint64(off))
			binary.LittleEndian.PutUint32(frame[9:13], uint32(wlen))
		}
		if segPos+int64(len(frame)) > segLimit {
			if segFile != nil {
				if err := segFile.Close(); err != nil {
					return err
				}
				segFile = nil
			}
			segNo++
			segFile, err = os.OpenFile(filepath.Join(tmp, fmt.Sprintf("stream.%03d", segNo)), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			segPos = 0
		}
		clear(entry[:])
		entry[0] = kind
		binary.LittleEndian.PutUint16(entry[2:4], uint16(segNo))
		binary.LittleEndian.PutUint64(entry[8:16], uint64(segPos))
		binary.LittleEndian.PutUint64(entry[16:24], uint64(off))
		binary.LittleEndian.PutUint32(entry[24:28], uint32(wlen))
		binary.LittleEndian.PutUint32(entry[28:32], uint32(len(blob)))
		copy(entry[32:52], h[:])
		if _, err := idxFile.Write(entry[:]); err != nil {
			return err
		}
		if _, err := segFile.Write(frame); err != nil {
			return err
		}
		segPos += int64(len(frame))
		dataBytes += wlen
		wireBytes += int64(len(frame))
		if rep != nil {
			rep.Add(chunkSize)
		}
	}
	if segFile != nil {
		if err := segFile.Close(); err != nil {
			return err
		}
		segFile = nil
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
		{"compression", "none"},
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

// Check verifies every part of an ssdstream1 bundle: every sha256.* file, index.bin geometry,
// every frame header against index.bin, and the BLAKE2b-160 hash of every unpacked data chunk.
func Check(ctx context.Context, rep *work.Report, dir string) error {
	kv, err := ReadImage(dir)
	if err != nil {
		return err
	}
	for k, want := range kv {
		fn, ok := strings.CutPrefix(k, "sha256.")
		if !ok {
			continue
		}
		if strings.Contains(fn, "/") || fn == ".." || fn == "." {
			return fmt.Errorf("invalid sha256 file name %q", fn)
		}
		b, err := os.ReadFile(filepath.Join(dir, fn))
		if err != nil {
			return fmt.Errorf("%s: %w", fn, err)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != want {
			return fmt.Errorf("%s: sha256 mismatch", fn)
		}
	}
	idx, err := os.ReadFile(filepath.Join(dir, "index.bin"))
	if err != nil {
		return err
	}
	if len(idx)%entrySize != 0 {
		return errors.New("index.bin size is not a multiple of 64 bytes")
	}
	n := len(idx) / entrySize
	wantFrames, err := strconv.Atoi(kv["frames"])
	if err != nil || n != wantFrames {
		return fmt.Errorf("index has %d entries, IMAGE says %s", n, kv["frames"])
	}
	totalBytes, _ := strconv.ParseInt(kv["data_bytes"], 10, 64)
	if rep != nil {
		rep.Phase("checking", totalBytes)
	}
	segs := map[uint16]*os.File{}
	defer func() {
		for _, f := range segs {
			_ = f.Close()
		}
	}()
	openSeg := func(seg uint16) (*os.File, error) {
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
	var hdr [37]byte
	for k := 0; k < n; k++ {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		ent := idx[k*entrySize : (k+1)*entrySize]
		kind := ent[0]
		seg := binary.LittleEndian.Uint16(ent[2:4])
		spos := int64(binary.LittleEndian.Uint64(ent[8:16]))
		off := binary.LittleEndian.Uint64(ent[16:24])
		wlen := binary.LittleEndian.Uint32(ent[24:28])
		clen := binary.LittleEndian.Uint32(ent[28:32])
		wantHash := ent[32:52]

		f, err := openSeg(seg)
		if err != nil {
			return err
		}
		if _, err := f.Seek(spos, io.SeekStart); err != nil {
			return err
		}
		switch kind {
		case 'D':
			if _, err := io.ReadFull(f, hdr[:37]); err != nil {
				return fmt.Errorf("frame %d: %w", k, err)
			}
			if hdr[0] != 'D' ||
				binary.LittleEndian.Uint64(hdr[1:9]) != off ||
				binary.LittleEndian.Uint32(hdr[9:13]) != wlen ||
				!bytes.Equal(hdr[13:33], wantHash) ||
				binary.LittleEndian.Uint32(hdr[33:37]) != clen {
				return fmt.Errorf("frame %d (offset %d): header differs from the index", k, off)
			}
			blob := make([]byte, clen)
			if _, err := io.ReadFull(f, blob); err != nil {
				return fmt.Errorf("frame %d: %w", k, err)
			}
			raw, err := unpackRawZstdFrame(blob)
			if err != nil {
				return fmt.Errorf("frame %d (offset %d): %w", k, off, err)
			}
			gotHash := blake2b160(raw)
			if !bytes.Equal(gotHash[:], wantHash) {
				return fmt.Errorf("frame %d (offset %d): content differs from the index", k, off)
			}
		case 'Z':
			if _, err := io.ReadFull(f, hdr[:13]); err != nil {
				return fmt.Errorf("frame %d: %w", k, err)
			}
			if hdr[0] != 'Z' ||
				binary.LittleEndian.Uint64(hdr[1:9]) != off ||
				binary.LittleEndian.Uint32(hdr[9:13]) != wlen {
				return fmt.Errorf("frame %d: zero frame header differs from the index", k)
			}
		default:
			return fmt.Errorf("frame %d: unknown type %q", k, kind)
		}
		if rep != nil {
			rep.Add(int64(wlen))
		}
	}
	return nil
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

// rawZstdFrame emits an RFC 8878 single-segment zstd frame holding DATA as raw or RLE blocks
// (identical to src/installer/ssdimg/streamfile.py raw_frame).
func rawZstdFrame(data []byte) []byte {
	out := make([]byte, 0, 9+len(data)+32)
	out = append(out, 0x28, 0xb5, 0x2f, 0xfd, 0xa0)
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(len(data)))
	out = append(out, sz[:]...)
	if len(data) == 0 {
		out = append(out, 1, 0, 0)
		return out
	}
	for off := 0; off < len(data); off += rawBlockLimit {
		end := min(off+rawBlockLimit, len(data))
		blk := data[off:end]
		last := uint32(0)
		if end == len(data) {
			last = 1
		}
		rle := len(blk) > 1 && allEqual(blk)
		kind := uint32(0)
		if rle {
			kind = 1
		}
		hdr := last | (kind << 1) | (uint32(len(blk)) << 3)
		out = append(out, byte(hdr), byte(hdr>>8), byte(hdr>>16))
		if rle {
			out = append(out, blk[0])
		} else {
			out = append(out, blk...)
		}
	}
	return out
}

func allEqual(b []byte) bool {
	first := b[0]
	for _, x := range b[1:] {
		if x != first {
			return false
		}
	}
	return true
}

func unpackRawZstdFrame(blob []byte) ([]byte, error) {
	if len(blob) < 9 || !bytes.Equal(blob[:5], []byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}) {
		return nil, errors.New("compressed zstd chunk: only uncompressed/RLE zstd frames are supported without a zstd decoder")
	}
	wantSize := int(binary.LittleEndian.Uint32(blob[5:9]))
	pos := 9
	out := make([]byte, 0, wantSize)
	for {
		if pos+3 > len(blob) {
			return nil, errors.New("truncated zstd block header")
		}
		hdr := uint32(blob[pos]) | uint32(blob[pos+1])<<8 | uint32(blob[pos+2])<<16
		pos += 3
		last := hdr & 1
		kind := (hdr >> 1) & 3
		n := int(hdr >> 3)
		switch kind {
		case 0:
			if pos+n > len(blob) {
				return nil, errors.New("truncated raw zstd block")
			}
			out = append(out, blob[pos:pos+n]...)
			pos += n
		case 1:
			if pos+1 > len(blob) {
				return nil, errors.New("truncated RLE zstd block")
			}
			out = append(out, bytes.Repeat(blob[pos:pos+1], n)...)
			pos++
		default:
			return nil, errors.New("compressed zstd block: unsupported without a zstd decoder")
		}
		if last != 0 {
			break
		}
	}
	if len(out) != wantSize {
		return nil, fmt.Errorf("chunk frame size %d differs from content size %d", len(out), wantSize)
	}
	return out, nil
}
