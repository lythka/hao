package place

import "context"

// What the recipe engine (work/recipe) uses of this package: rows read from any folder of rows, and a row checked at the
// place its copy was made.

// NewTree is the hao tree at TOP without the rows of an assembly: Rows reads a folder of them.
func NewTree(top string) (*Tree, error) { return newTree(top) }

// Top is the tree's folder.
func (t *Tree) Top() string { return t.top }

// At is R for the copy of its file or folder at PATH: Check then reads the copy.
func (r Row) At(path string) Row {
	r.Path = path
	return r
}

// Without are the paths R's sha256 leaves out: made later, so they may be absent.
func (r Row) Without() []string { return r.without }

// Hash is what R's sha256 column says about the file or folder at PATH.
func (r Row) Hash(ctx context.Context, path string, count func(int64)) (string, error) {
	return r.hashRow(ctx, path, count)
}

// HashKnown is Hash of the folder PATH whose files in KNOWN (path below PATH to sha256) were read just now: their sha256 is
// taken from KNOWN, any other file is read. Names, modes and folders are always the folder's own.
func (r Row) HashKnown(ctx context.Context, path string, known map[string]string, count func(int64)) (string, error) {
	return r.hashWith(ctx, path, known, nil, count)
}

// Owned refuses PATH when a name on the way to it belongs to someone else than root, the user UID or the user who ran sudo.
func Owned(path string, uid int) error { return owned(path, uid) }

// PathNames returns every component visited while resolving an absolute path,
// including the directories containing symlinks before their targets are followed.
func PathNames(path string) ([]string, error) { return onTheWay(path) }
