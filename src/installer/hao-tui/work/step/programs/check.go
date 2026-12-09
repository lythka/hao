// Package programs verifies hashes of installed files using a late call's declared read set.
package programs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// Hash reads exactly size bytes. It also permits cancellation during large cache-file checks.
func Hash(ctx context.Context, r io.ReaderAt, size int64) (string, error) {
	h := sha256.New()
	b := make([]byte, 256<<10)
	if size < 0 {
		return "", errors.New("invalid file size")
	}
	for pos := int64(0); pos < size; {
		if err := context.Cause(ctx); err != nil {
			return "", err
		}
		n := min(int64(len(b)), size-pos)
		p := b[:n]
		got, err := r.ReadAt(p, pos)
		if int64(got) != n {
			return "", io.ErrUnexpectedEOF
		}
		if err != nil && err != io.EOF {
			return "", err
		}
		h.Write(p)
		pos += n
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type InstalledCheck struct{}

func (InstalledCheck) Spec() patch.LateSpec {
	for _, s := range patch.LateFuncs() {
		if s.Name == "installed.check" {
			return s
		}
	}
	panic("missing installed.check")
}

// Run compares any supplied release digests and atomically publishes the receipt.
func (c InstalledCheck) Run(ctx context.Context, env patch.LateEnv, path string, call patch.LateCall) error {
	hashes, err := Verify(call, func(p string) (string, error) {
		r, size, err := env.Open(p)
		if err != nil {
			return "", err
		}
		return Hash(ctx, r, size)
	})
	if err != nil {
		return err
	}
	b, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	out, err := env.Create(path)
	if err != nil {
		return err
	}

	if _, err = out.Write(append(b, '\n')); err != nil {
		return errors.Join(err, out.Discard())
	}
	if err = out.Commit(); err != nil {
		return errors.Join(err, out.Discard())
	}
	return nil
}

// Verify runs the declared installed.check read set against the given digest reader.
func Verify(call patch.LateCall, digest func(string) (string, error)) (map[string]string, error) {
	if err := call.Check(); err != nil {
		return nil, err
	}
	if call.Name != "installed.check" {
		return nil, errors.New("expected installed.check")
	}
	paths := call.Args["paths"].([]any)
	want, _ := call.Args["sha256"].([]any)
	if want != nil && len(want) != len(paths) {
		return nil, errors.New("digest count differs from path count")
	}
	hashes := map[string]string{}
	for i, value := range paths {
		p := value.(string)
		sum, err := digest(p)
		if err != nil {
			return nil, err
		}
		if want != nil && want[i] != sum {
			return nil, fmt.Errorf("installed digest differs for %s", p)
		}
		hashes[p] = sum
	}
	return hashes, nil
}
