package tahoe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// placeAll gives the checked rows their places, except where a right one is already. What was there and not right goes into the private folder, and with it.
func (m *maker) placeAll(staged map[string]string) error {
	for i, r := range m.rows {
		if m.right[r.Name] {
			continue
		}
		to := r.Path
		if r.Name == "tahoe_os_cache_x86_64h" {
			to = filepath.Dir(to)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return apple27.Failed("a part of macOS Tahoe could not be put in place", err)
		}
		err := os.Rename(to, m.path("old", fmt.Sprint(i)))
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			err = os.Rename(staged[r.Name], to)
		}
		if err != nil {
			return apple27.Failed("a part of macOS Tahoe could not be put in place", err)
		}
	}
	return nil
}

// wrong is a part that did not come out as pinned.
func wrong(err error) error {
	return &work.Stop{What: "macOS Tahoe's Intel files did not come out as this release expects", Why: "a checksum is different",
		Left: "they were removed", Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
}
