package recipe

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// OpenSpecEdits opens the exact source kit named by the signed release. Edits
// are read from authenticated bytes even if the unpacked checkout is changed.
func OpenSpecEdits(ctx context.Context, file string, size int64, digest, commit string) (*SpecEdits, error) {
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(file, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || size < 1 || st.Size() != size {
		return nil, errors.New("source kit has the wrong size or type")
	}
	compressed, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(compressed)
	if int64(len(compressed)) != size || hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("source kit checksum differs from the release")
	}
	z, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	r := tar.NewReader(z)
	e := &SpecEdits{specs: map[string][]byte{}}
	var source struct {
		Commit string
		Dirty  bool
	}
	for {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag != tar.TypeReg || name != ".hao-source" && !(strings.HasPrefix(name, "patches/") && strings.HasSuffix(name, ".json")) {
			continue
		}
		if path.Clean(name) != name {
			return nil, fmt.Errorf("invalid source member %s", name)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		if name == ".hao-source" {
			if source.Commit != "" {
				return nil, errors.New("duplicate source commit")
			}
			if err := json.Unmarshal(b, &source); err != nil {
				return nil, err
			}
		} else {
			if _, ok := e.specs[name]; ok {
				return nil, fmt.Errorf("duplicate recipe source %s", name)
			}
			e.specs[name] = b
		}
	}
	if commit == "" || source.Commit != commit || source.Dirty {
		return nil, errors.New("source kit was not produced from the release commit")
	}
	return e, nil
}
