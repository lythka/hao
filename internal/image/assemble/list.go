package assemble

import (
	"context"
	"io"

	diskimg "github.com/lythka/hao/internal/disk/image"
)

// Entry is one path of a volume.
type Entry = diskimg.Entry

// Compare is how two lists are compared.
type Compare = diskimg.Compare

// Difference is one path that is not the same in two lists.
type Difference = diskimg.Difference

// ListVolume lists everything below DIR that is on DIR's own volume, in the order of the paths, one JSON object per line to W.
func ListVolume(ctx context.Context, dir string, w io.Writer, count func(int64)) error {
	return diskimg.ListVolume(ctx, dir, w, count)
}

// ReadList reads what ListVolume wrote.
func ReadList(r io.Reader) ([]Entry, error) {
	return diskimg.ReadList(r)
}
