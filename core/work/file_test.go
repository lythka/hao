package work

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileHelpers(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	data := bytes.Repeat([]byte("hao"), 1<<20) // three blocks
	want := SHA256(data)
	if err := os.WriteFile(filepath.Join(dir, "a"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	var counted int64
	count := func(n int64) { counted += n }
	if got, err := HashFile(ctx, root, "a", count); err != nil || got != want || counted != int64(len(data)) {
		t.Fatalf("HashFile: %s %v, counted %d", got, err, counted)
	}
	if got, err := HashFile(ctx, nil, filepath.Join(dir, "link"), nil); err != nil || got != want {
		t.Fatalf("a path follows its link: %s %v", got, err)
	}
	if _, err := HashFile(ctx, root, "link", nil); err == nil {
		t.Fatal("a link was followed through the root")
	}

	sum, n, err := NewFile(ctx, root, "b", 0o600, bytes.NewReader(data), nil)
	if err != nil || sum != want || n != int64(len(data)) {
		t.Fatalf("NewFile: %s %d %v", sum, n, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "b")); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("NewFile wrote %d bytes, %v", len(got), err)
	}
	if _, _, err := NewFile(ctx, root, "link", 0o600, strings.NewReader("x"), nil); err == nil {
		t.Fatal("NewFile wrote through a link")
	}

	at := bytes.NewReader(data)
	if got, err := HashAt(ctx, at, 3, 6, nil); err != nil || got != SHA256(data[3:9]) {
		t.Fatalf("HashAt: %s %v", got, err)
	}
	if _, err := HashAt(ctx, at, 3, int64(len(data)), nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("HashAt past the end: %v", err)
	}

	full := errors.New("full")
	counted = 0
	if _, _, err := CopyHash(ctx, failing{full}, bytes.NewReader(data), count); !errors.Is(err, full) || counted != 0 {
		t.Fatalf("CopyHash to a full drive: %v, counted %d", err, counted)
	}

	stop := errors.New("stopped")
	cut, cancel := context.WithCancelCause(ctx)
	cancel(stop)
	if _, _, err := Hash(cut, bytes.NewReader(data), nil); !errors.Is(err, stop) {
		t.Fatalf("Hash after the end: %v", err)
	}
	if _, err := Reader(cut, bytes.NewReader(data), nil).Read(make([]byte, 1)); !errors.Is(err, stop) {
		t.Fatalf("Reader after the end: %v", err)
	}
	cut, cancel = context.WithCancelCause(ctx)
	var w bytes.Buffer
	if n, err := Copy(cut, &w, bytes.NewReader(data), func(int64) { cancel(stop) }); !errors.Is(err, stop) || n != 1<<20 {
		t.Fatalf("Copy that ends after one block: %d %v", n, err)
	}

	p := filepath.Join(dir, "exact")
	if err := WriteNew(p, []byte("hi"), 0o755); err != nil {
		t.Fatalf("WriteNew: %v", err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("WriteNew mode: %v %v", st, err)
	}
	if err := WriteNew(p, []byte("again"), 0o644); err == nil {
		t.Fatal("WriteNew overwrote existing file")
	}
	var line bytes.Buffer
	TreeHashLine(&line, "a/b", 0o104755, "file deadbeef")
	if got := line.String(); got != "a/b 4755 file deadbeef\n" {
		t.Fatalf("TreeHashLine: %q", got)
	}
}

type failing struct{ err error }

func (f failing) Write([]byte) (int, error) { return 0, f.err }
