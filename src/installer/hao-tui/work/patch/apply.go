package patch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Source gives a patch the files it reads, by the names in its index. The size is how many bytes the reader has.
type Source interface {
	Open(name string) (io.ReaderAt, int64, error)
}

// Result is what Apply made.
type Result struct {
	Size     int64
	SHA256   string
	Copied   int64 // bytes that came from sources
	Inserted int64 // bytes that came from the pack
}

// ErrLate is the cause of Apply's refusal of a late patch: the assembler runs those.
var ErrLate = errors.New("a late patch is run by the assembler")

// stop turns ERR into what a person reads. An error of the context stays what it is.
func (p *Patch) stop(err error) error {
	var s *work.Stop
	if err == nil || errors.As(err, &s) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if ctxErr := new(errBody); errors.As(err, ctxErr) {
		return &work.Stop{What: fmt.Sprintf("the patch for %s cannot be used", p.entry.Path), Why: err.Error(),
			Left: "what was written for it is not complete and must not be used",
			Do:   []string{"get the release again: this patch pack is not the one hao was made with"}, Err: err}
	}
	return &work.Stop{What: fmt.Sprintf("%s could not be made", p.entry.Path), Why: err.Error(),
		Left: "what was written for it is not complete and must not be used", Err: err}
}

// Apply makes the output of P from the sources SRC gives and writes it to W. Every source is checked against its size
// and sha256 from the same reader its bytes are then taken from. What W holds is the output only when Apply returns no
// error: the caller gives a new private file and names it afterwards. Apply never writes to a source.
func (p *Patch) Apply(ctx context.Context, src Source, w io.Writer) (Result, error) {
	res, err := p.apply(ctx, src, w)
	return res, p.stop(err)
}

func (p *Patch) count(n int64) {
	if p.Count != nil {
		p.Count(n)
	}
}

func (p *Patch) apply(ctx context.Context, src Source, w io.Writer) (Result, error) {
	e := &p.entry
	if e.Kind == KindLate {
		return Result{}, &work.Stop{What: fmt.Sprintf("%s is not made from the patch pack", e.Path),
			Why: fmt.Sprintf("it is made during the build by %s", e.Late.Name), Left: "nothing was written", Err: ErrLate}
	}
	readers := make([]io.ReaderAt, len(e.Sources))
	for i, s := range e.Sources {
		r, size, err := src.Open(s.Name)
		if err != nil {
			return Result{}, fmt.Errorf("%s cannot be read: %w", s.Name, err)
		}
		if size != s.Size {
			return Result{}, wrongInput(e, s, fmt.Sprintf("it has %d bytes, not %d", size, s.Size))
		}
		readers[i] = r
	}
	out := &sink{w: w, h: sha256.New(), count: p.count}
	var res Result
	switch e.Kind {
	case KindFile:
		// One pass: the source is the output, so the output's sha256 is the source's.
		if err := out.copyFrom(ctx, readers[0], 0, e.Sources[0].Size); err != nil {
			return res, err
		}
		res.Copied = out.n
	case KindDoc:
		data := make([]byte, e.Sources[0].Size) // at most MaxDoc
		if _, err := io.ReadFull(io.NewSectionReader(readers[0], 0, int64(len(data))), data); err != nil {
			return res, fmt.Errorf("%s cannot be read: %w", e.Sources[0].Name, err)
		}
		p.count(int64(len(data)))
		if got := sum(data); got != e.Sources[0].SHA256 {
			return res, wrongInput(e, e.Sources[0], fmt.Sprintf("its sha256 is %s, not %s", got, e.Sources[0].SHA256))
		}
		body, err := p.body(ctx)
		if err != nil {
			return res, err
		}
		raw, err := io.ReadAll(body) // at most MaxDoc: the index was held against it
		if err != nil {
			return res, err
		}
		changes, err := parseChanges(raw)
		if err != nil {
			return res, badBody("%v", err)
		}
		counts := make([]int64, len(e.Groups))
		for i, c := range changes {
			if c.Group >= len(counts) {
				return res, badBody("change %d names a reason that is not there", i)
			}
			counts[c.Group]++
		}
		for i, g := range e.Groups {
			if counts[i] != g.Pieces {
				return res, badBody("reason %.40q has other changes than the index says", g.ID)
			}
		}
		made, err := ChangeDoc(data, changes)
		if err != nil {
			return res, err
		}
		if _, err := out.Write(made); err != nil {
			return res, err
		}
	default:
		for i, s := range e.Sources {
			got, err := hashRange(ctx, readers[i], 0, s.Size, p.count)
			if err != nil {
				return res, fmt.Errorf("%s cannot be read: %w", s.Name, err)
			}
			if got != s.SHA256 {
				return res, wrongInput(e, s, fmt.Sprintf("its sha256 is %s, not %s", got, s.SHA256))
			}
		}
		body, err := p.body(ctx)
		if err != nil {
			return res, err
		}
		buf := make([]byte, chunk)
		err = walk(ctx, e, body, func(pc Piece, data io.Reader) error {
			if pc.Copy {
				return out.copyFrom(ctx, readers[pc.Source], pc.Offset, pc.Length)
			}
			for data.(*io.LimitedReader).N > 0 {
				if err := ctx.Err(); err != nil {
					return context.Cause(ctx)
				}
				n, err := data.Read(buf)
				if n > 0 {
					if _, werr := out.Write(buf[:n]); werr != nil {
						return werr
					}
				}
				if err != nil {
					if err == io.EOF {
						return badBody("its bytes end early")
					}
					return err
				}
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		res.Copied, res.Inserted = e.Copied, e.Inserted
	}
	res.Size, res.SHA256 = out.n, hex.EncodeToString(out.h.Sum(nil))
	if res.Size != e.Output.Size || res.SHA256 != e.Output.SHA256 {
		if e.Kind == KindFile {
			return res, wrongInput(e, e.Sources[0], fmt.Sprintf("its sha256 is %s, not %s", res.SHA256, e.Output.SHA256))
		}
		return res, fmt.Errorf("the result has %d bytes and sha256 %s, not the %d bytes and %s that were meant",
			res.Size, res.SHA256, e.Output.Size, e.Output.SHA256)
	}
	return res, nil
}

func wrongInput(e *Entry, s SourceRef, why string) error {
	return &work.Stop{What: fmt.Sprintf("%s cannot be made", e.Path),
		Why:  fmt.Sprintf("%s is not the file the patch was made for: %s", s.Name, why),
		Left: "what was written for it is not complete and must not be used",
		Do:   []string{"use the macOS and the hao release that belong together"}}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// sink writes the output and hashes what was written.
type sink struct {
	w     io.Writer
	h     hash.Hash
	n     int64
	count func(int64)
	buf   []byte
}

func (s *sink) Write(b []byte) (int, error) {
	n, err := s.w.Write(b)
	s.h.Write(b[:n])
	s.n += int64(n)
	s.count(int64(n))
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return n, fmt.Errorf("writing the output: %w", err)
	}
	return n, nil
}

func (s *sink) copyFrom(ctx context.Context, r io.ReaderAt, offset, length int64) error {
	if s.buf == nil {
		s.buf = make([]byte, chunk)
	}
	for length > 0 {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		n := int(min(length, int64(len(s.buf))))
		if _, err := io.ReadFull(io.NewSectionReader(r, offset, int64(n)), s.buf[:n]); err != nil {
			return fmt.Errorf("reading %d bytes at %d of a source: %w", n, offset, err)
		}
		if _, err := s.Write(s.buf[:n]); err != nil {
			return err
		}
		offset, length = offset+int64(n), length-int64(n)
	}
	return nil
}

// Files is a Source of files on disk, for names the caller chose. Close closes what was opened.
type Files struct {
	Paths map[string]string // name in the index -> path
	open  []*os.File
}

// Open opens the file NAME stands for.
func (f *Files) Open(name string) (io.ReaderAt, int64, error) {
	path, ok := f.Paths[name]
	if !ok {
		return nil, 0, fmt.Errorf("no file was given for %q", name)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	f.open = append(f.open, file)
	st, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", path)
	}
	return file, st.Size(), nil
}

// Close closes every file Open opened.
func (f *Files) Close() error {
	var first error
	for _, file := range f.open {
		if err := file.Close(); err != nil && first == nil {
			first = err
		}
	}
	f.open = nil
	return first
}

// Memory is a Source of bytes in memory, for tests and small files.
type Memory map[string][]byte

// Open gives the bytes NAME stands for.
func (m Memory) Open(name string) (io.ReaderAt, int64, error) {
	b, ok := m[name]
	if !ok {
		return nil, 0, fmt.Errorf("no file was given for %q", name)
	}
	return bytes.NewReader(b), int64(len(b)), nil
}

// ApplyFile applies P into a new private file beside PATH and gives it the name PATH only when the output is right.
// On any error nothing is left behind and a file that was at PATH is as it was. Mode, owner and flags are the
// caller's to set: this makes the bytes.
func (p *Patch) ApplyFile(ctx context.Context, src Source, path string) (res Result, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hao-patch-*")
	if err != nil {
		return res, p.stop(err)
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if res, err = p.Apply(ctx, src, tmp); err != nil {
		return res, err
	}
	if err = tmp.Sync(); err != nil {
		return res, p.stop(err)
	}
	if err = tmp.Close(); err != nil {
		return res, p.stop(err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return res, p.stop(err)
	}
	return res, nil
}
