package pysite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// TestTheRealWheels makes the row from the pinned wheels; it is what hao's row says, or Make fails. HAO_PYSITE_TOP is a hao
// tree of its own (not a checkout with a shared store: the row is written into its store/) that has the wheels' rows in
// place. A row that is there is kept, so a second making needs it moved away.
func TestTheRealWheels(t *testing.T) {
	top := os.Getenv("HAO_PYSITE_TOP")
	if top == "" {
		t.Skip("HAO_PYSITE_TOP is not set")
	}
	if st, err := os.Lstat(filepath.Join(top, "store")); err != nil || !st.IsDir() {
		t.Fatalf("%s/store is not a folder of its own: %v", top, err)
	}
	tree, err := place.OpenTree(top, "mbp92-26B131")
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Top: top, Tree: tree, Work: filepath.Join(top, "store/tmp"), Commit: "test"}
	if err := os.MkdirAll(c.Work, 0o755); err != nil {
		t.Fatal(err)
	}
	end, err := run(t, c, nil)
	row, _ := tree.Find(Row)
	t.Logf("%v: %s, pinned %s", end.State, row.Path, row.SHA256)
	if err != nil || !end.State.OK() {
		var s *work.Stop
		if errors.As(err, &s) {
			err = fmt.Errorf("%w (%v)", err, s.Err)
		}
		t.Fatal(err)
	}
	if err := row.Check(t.Context(), func(int64) {}); err != nil {
		t.Error(err)
	}
	clean(t, c)
}
