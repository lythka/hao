package place

import (
	"context"

	"github.com/lythka/hao/internal/core/artifact"
)

type rowStoreAdapter struct{ tree *Tree }
type rowHandleAdapter struct{ row Row }

// RowStore returns an artifact.RowStore view of t so producers never import internal/image/place.
func (t *Tree) RowStore() artifact.RowStore {
	if t == nil {
		return nil
	}
	return rowStoreAdapter{tree: t}
}

func (a rowStoreAdapter) Find(name string) (artifact.RowHandle, bool) {
	r, ok := a.tree.Find(name)
	if !ok {
		return nil, false
	}
	return rowHandleAdapter{row: r}, true
}

func (h rowHandleAdapter) Name() string          { return h.row.Name }
func (h rowHandleAdapter) Path() string          { return h.row.Path }
func (h rowHandleAdapter) SHA256() string        { return h.row.SHA256 }
func (h rowHandleAdapter) At(p string) artifact.RowHandle {
	return rowHandleAdapter{row: h.row.At(p)}
}
func (h rowHandleAdapter) Check(ctx context.Context, count func(int64)) error {
	return h.row.Check(ctx, count)
}
func (h rowHandleAdapter) HashKnown(ctx context.Context, path string, known map[string]string, count func(int64)) (string, error) {
	return h.row.HashKnown(ctx, path, known, count)
}
func (h rowHandleAdapter) Complete(rel, from string) error {
	return h.row.Complete(rel, from)
}
