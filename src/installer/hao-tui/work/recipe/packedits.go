package recipe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// PackEdits applies pre-compiled patches from a verified patches.haop pack via work/patch.Pack.Apply:
// no symbol searching, pattern scanning or ad-hoc signing happens at apply time. When Fallback is nil,
// any recipe/path/input missing from Pack is refused.
type PackEdits struct {
	Pack     *patch.Pack
	Fallback Edits
}

// OpenPackEdits opens PATH (checking its SHA256 when want != "") and returns a PackEdits backed by it,
// along with a closer for the underlying pack file.
func OpenPackEdits(path, want string, fallback Edits) (*PackEdits, func() error, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	pack, err := patch.Open(f, st.Size(), want)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return &PackEdits{Pack: pack, Fallback: fallback}, f.Close, nil
}

// Apply applies every spec of C in order using pre-built entries from Pack.
func (pe *PackEdits) Apply(ctx context.Context, c Change, w io.Writer) error {
	if pe == nil || pe.Pack == nil {
		if pe != nil && pe.Fallback != nil {
			return pe.Fallback.Apply(ctx, c, w)
		}
		return errors.New("no patch pack was opened")
	}
	if len(c.Specs) == 0 {
		return errors.New("no patch specs to apply")
	}
	curR := c.Input
	curSize := c.Size
	curSHA, err := sha256ReaderAt(curR, curSize)
	if err != nil {
		return err
	}

	// Verify the first link exists before writing anything to W so Fallback can cleanly replay from c.Input.
	first, err := pe.Pack.Find(c.Specs[0].Recipe, c.Path, curSHA)
	if err != nil {
		if pe.Fallback != nil {
			return pe.Fallback.Apply(ctx, c, w)
		}
		return err
	}

	for i, s := range c.Specs {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		var p *patch.Patch
		if i == 0 {
			p = first
		} else {
			p, err = pe.Pack.Find(s.Recipe, c.Path, curSHA)
			if err != nil {
				if pe.Fallback != nil {
					return pe.Fallback.Apply(ctx, c, w)
				}
				return err
			}
		}
		src := &changeSource{input: curR, size: curSize, file: c.File}
		if i == len(c.Specs)-1 {
			_, err := p.Apply(ctx, src, w)
			return err
		}
		var buf bytes.Buffer
		res, err := p.Apply(ctx, src, &buf)
		if err != nil {
			return err
		}
		next := buf.Bytes()
		curR, curSize, curSHA = bytes.NewReader(next), int64(len(next)), res.SHA256
	}
	return nil
}

func sha256ReaderAt(r io.ReaderAt, size int64) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(r, 0, size)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// changeSource resolves patch source names against the current input reader and Change.File.
type changeSource struct {
	input io.ReaderAt
	size  int64
	file  func(FileRef) ([]byte, error)
}

func (s *changeSource) Open(name string) (io.ReaderAt, int64, error) {
	if name == patch.InputName {
		return s.input, s.size, nil
	}
	if s.file == nil {
		return nil, 0, fmt.Errorf("no source resolver for %s", name)
	}
	switch {
	case strings.HasPrefix(name, "layer/"):
		rest := strings.TrimPrefix(name, "layer/")
		kind, rel, ok := strings.Cut(rest, "/")
		if !ok || kind == "" || rel == "" {
			return nil, 0, fmt.Errorf("invalid layer source %q", name)
		}
		b, err := s.file(FileRef{Kind: kind, Path: rel})
		if err != nil {
			return nil, 0, err
		}
		return bytes.NewReader(b), int64(len(b)), nil
	case strings.HasPrefix(name, "kit/"):
		rest := strings.TrimPrefix(name, "kit/")
		row, rel, _ := strings.Cut(rest, "/")
		if row == "" {
			return nil, 0, fmt.Errorf("invalid kit source %q", name)
		}
		b, err := s.file(FileRef{Kind: "hao", Row: row, Source: rel})
		if err != nil {
			return nil, 0, err
		}
		return bytes.NewReader(b), int64(len(b)), nil
	default:
		return nil, 0, fmt.Errorf("unknown patch source %q", name)
	}
}
