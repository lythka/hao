package place

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// RuntimeRow identifies the two public runtime archives with a pinned sparse payload.
func RuntimeRow(name string) bool {
	return name == "hao_runtime" || name == "hao_runtime_fold_catalog"
}

// An incomplete runtime may wait for its producer only if its published
// files match the row's pinned manifest. Check the archive portion before
// another tool consumes it, including when reusing a previous placement.
func (r Row) runtimeArchive(ctx context.Context, made []madeFile, count func(int64)) error {
	var generated []string
	for _, m := range made {
		rel, ok := strings.CutPrefix(m.Path, "payload/")
		if !ok {
			return fmt.Errorf("invalid runtime output name %q", m.Path)
		}
		generated = append(generated, rel)
	}
	for _, c := range r.checks {
		if c.kind == "payload" && hex64.MatchString(c.values["manifest_sha256"]) {
			if bad := r.payload(ctx, c, generated, nil, count); len(bad) != 0 {
				return errors.New(bad[0])
			}
			return nil
		}
	}
	return errors.New("the public runtime payload has no pinned manifest")
}
