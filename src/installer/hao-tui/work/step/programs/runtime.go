package programs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// RuntimeFiles checks the payload's root files after the overlays have installed them.
func RuntimeFiles(ctx context.Context, sys, payload *os.Root) (map[string]string, error) {
	b, err := payload.ReadFile("payload-manifest.json")
	if err != nil {
		return nil, err
	}
	var m struct{ Files map[string]string }
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	var paths, pins []any
	for _, name := range slices.Sorted(maps.Keys(m.Files)) {
		p, ok := strings.CutPrefix(name, "root/")
		if !ok {
			continue
		}
		if !fs.ValidPath(p) {
			return nil, fmt.Errorf("invalid runtime path %s", p)
		}
		st, err := payload.Lstat(name)
		if errors.Is(err, os.ErrNotExist) && strings.HasPrefix(name, "root/usr/lib/hao/aot/") {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid runtime source %s", p)
		}
		paths = append(paths, p)
		pins = append(pins, m.Files[name])
	}
	return Verify(patch.LateCall{Name: "installed.check", Args: map[string]any{"paths": paths, "sha256": pins}}, func(p string) (string, error) {
		f, err := vol.OpenPlain(sys, p)
		if err != nil {
			return "", err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return "", err
		}
		return Hash(ctx, f, st.Size())
	})
}
