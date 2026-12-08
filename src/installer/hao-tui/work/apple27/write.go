package apple27

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// unfinished ends the name of a file that is not whole or not checked yet.
const unfinished = ".unfinished"

const block = 4 << 20

// part is a file being written: hashed on the way, under an unfinished name until place.
type part struct {
	f      *os.File // nil once finished
	dst    string
	h      hash.Hash
	n      int64
	placed bool
}

// newPart begins DST. What an earlier run left unfinished is replaced.
func newPart(dst string) (*part, error) {
	if err := os.Remove(dst + unfinished); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(dst+unfinished, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	return &part{f: f, dst: dst, h: sha256.New()}, nil
}

func (p *part) name() string { return filepath.Base(p.dst) }

func (p *part) sum() string { return hex.EncodeToString(p.h.Sum(nil)) }

// Write implements io.Writer: the bytes go to the disk and into the hash side by side.
func (p *part) Write(b []byte) (int, error) {
	hashed := make(chan struct{})
	go func() { p.h.Write(b); close(hashed) }()
	n, err := p.f.Write(b)
	<-hashed
	p.n += int64(n)
	return n, err
}

// fill writes R to its end and counts it in REP (nil: not counted).
func (p *part) fill(ctx context.Context, r io.Reader, rep *work.Report) error {
	buf := make([]byte, block)
	for {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			if _, err := p.Write(buf[:n]); err != nil {
				return err
			}
			if rep != nil {
				rep.Add(int64(n))
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return context.Cause(ctx) // a program that was stopped ends its output too
		}
		if err != nil {
			return err
		}
	}
}

// finish flushes the file to the disk and closes it. It keeps its unfinished name.
func (p *part) finish() error {
	err := errors.Join(p.f.Chmod(0o644), p.f.Sync(), p.f.Close())
	p.f = nil
	return err
}

// place gives the finished file its name.
func (p *part) place() error {
	err := os.Rename(p.dst+unfinished, p.dst)
	p.placed = err == nil
	return err
}

// drop removes the file unless it has its name.
func (p *part) drop() {
	if p.f != nil {
		p.f.Close()
		p.f = nil
	}
	if !p.placed {
		os.Remove(p.dst + unfinished)
	}
}

// sum is the sha256 of R, counted in REP.
func sum(ctx context.Context, r io.Reader, rep *work.Report) (string, error) {
	h, buf := sha256.New(), make([]byte, block)
	for {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		n, err := r.Read(buf)
		h.Write(buf[:n])
		rep.Add(int64(n))
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

func sumFile(ctx context.Context, path string, rep *work.Report) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return sum(ctx, f, rep)
}

// treeSum is the row sha256 (pipeline/lock.py content_sha256) of a folder of plain 0644 files, NAME to sha256.
func treeSum(files map[string]string) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(h, "%s 0644 file %s\n", name, files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// failed is a failure while making a part.
func failed(what string, err error) error {
	s := &work.Stop{What: what, Left: "nothing half-written was left behind", Do: []string{"Start again: what is finished is kept."}, Err: err}
	switch {
	case errors.Is(err, syscall.ENOSPC):
		s.Why, s.Do = "there is no space left", []string{"Free some space, or use a larger drive, and start again."}
	case errors.Is(err, syscall.EIO), errors.Is(err, syscall.ENXIO), errors.Is(err, syscall.ENODEV):
		s.Why, s.Do = "the drive does not answer", []string{"Connect the drive directly to the Mac, not through a hub, and start again."}
	case err != nil:
		s.Why = strings.TrimSpace(err.Error())
	}
	return s
}

// wrong is a part that is whole but not the pinned one.
func wrong(what, got string, pin Pin) error {
	return &work.Stop{What: what + " did not come out as this release expects", Why: "the checksum is different", Left: "it was removed",
		Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: fmt.Errorf("sha256 %s, want %s", got, pin.SHA256)}
}

// stopped is why the step ended: the person's own stop rather than the failure it caused.
func stopped(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}
