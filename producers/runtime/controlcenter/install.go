package controlcenter

import (
	"fmt"
	"os"

	"github.com/lythka/hao/core/work"
)

func stopped(what string, err error) error {
	return &work.Stop{What: "Control Center did not get its transition guards", Why: what, Left: "nothing was written",
		Do: []string{"Build with the macOS 27.2.1 (26B131) files and the hao-runtime payload this release names"}, Err: err}
}

// plain reads the file NAME of ROOT, which must be a plain file itself: a link, a folder or nothing there is refused.
func plain(root *os.Root, name string) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("cc-guards: %s is missing or a link; nothing written", name)
	}
	return root.ReadFile(name)
}
