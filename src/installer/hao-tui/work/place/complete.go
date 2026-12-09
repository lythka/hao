package place

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Complete moves FROM, a file or folder this Mac made for the row, to REL in the row's folder, in place of whatever is
// there. The folders on the way that are missing are made 0755, as the row's sha256 records them, whatever the
// person's umask; a folder on the way that is a link or a file is refused. FROM is on the row's volume, its modes set.
func (r Row) Complete(rel, from string) error {
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("%s is not a path inside the row %s", rel, r.Name)
	}
	at := r.Path
	for _, part := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if part == "." {
			break
		}
		at = filepath.Join(at, part)
		st, err := os.Lstat(at)
		if err == nil && !st.IsDir() {
			return fmt.Errorf("%s is not a folder", at)
		}
		if err != nil {
			if err := errors.Join(os.Mkdir(at, 0o755), os.Chmod(at, 0o755)); err != nil {
				return err
			}
		}
	}
	to := filepath.Join(r.Path, rel)
	if err := os.RemoveAll(to); err != nil {
		return err
	}
	return os.Rename(from, to)
}
