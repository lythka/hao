package cryptex

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// merged counts what mergeRosetta did.
type merged struct {
	added, universal int64
	replaced         []string
}

// mergeRosetta adds RosettaOS, mounted at SOURCE, to the OS cryptex being built at TARGET: what the cryptex lacks is
// copied (the Intel-only files), and a Mach-O file both have gets RosettaOS's slices beside its own, neither's code or
// signature changed. Everything else of the cryptex stays (cryptex.py merge_rosetta). The files REPLACED of RosettaOS's
// x86_64 cache family are counted and not copied: the step writes the repaired or rebuilt ones in their place.
func (t *Tools) mergeRosetta(ctx context.Context, source, target string, replaced []string, parallel bool) (merged, error) {
	m := merged{replaced: replaced}
	src, err := os.OpenRoot(source)
	if err != nil {
		return m, err
	}
	defer src.Close()
	dst, err := os.OpenRoot(target)
	if err != nil {
		return m, err
	}
	defer dst.Close()
	c := copier{source, target, src, dst, t.apple()}
	return m, t.merge(ctx, c, ".", &m, parallel)
}

func (t *Tools) merge(ctx context.Context, c copier, dir string, m *merged, parallel bool) error {
	f, err := c.source.Open(dir)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	type copyJob struct {
		rel     string
		symlink bool
	}
	var copyJobs []copyJob
	for _, e := range entries {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		rel := path.Join(dir, e.Name())
		there, err := c.target.Lstat(rel)
		if errors.Is(err, os.ErrNotExist) {
			if dir != dyldDir || !slices.Contains(m.replaced, e.Name()) {
				if parallel {
					copyJobs = append(copyJobs, copyJob{rel: rel, symlink: e.Type()&os.ModeSymlink != 0})
				} else if err := c.path(ctx, rel, e.Type()&os.ModeSymlink != 0); err != nil {
					return err
				}
			}
			m.added++
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case e.IsDir() && there.IsDir():
			if err := t.merge(ctx, c, rel, m, parallel); err != nil {
				return err
			}
		case e.Type().IsRegular() && there.Mode().IsRegular():
			if err := t.mergeFile(ctx, c, rel, m); err != nil {
				return err
			}
		}
	}
	if len(copyJobs) > 0 {
		g, gctx := errgroup.WithContext(ctx)
		// Cap raw-image writers to 2 to avoid APFS extent fragmentation during apfs_prepare_cryptex.
		g.SetLimit(min(runtime.GOMAXPROCS(0), 2))
		for _, job := range copyJobs {
			g.Go(func() error {
				return c.path(gctx, job.rel, job.symlink)
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
	}
	return nil
}

// mergeFile makes the file REL of the target universal when the source's file has slices it lacks.
func (t *Tools) mergeFile(ctx context.Context, c copier, rel string, m *merged) error {
	from, to := filepath.Join(c.src, rel), filepath.Join(c.dst, rel)
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	magic := make([]byte, 4)
	if n, _ := io.ReadFull(in, magic); !cachefix.IsMachO(magic[:n]) {
		return nil
	}
	original, err := os.ReadFile(to)
	if err != nil {
		return err
	}
	addition, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	both, err := cachefix.Combine(original, addition)
	if err != nil {
		return errors.New(rel + ": " + err.Error())
	}
	if both == nil || len(both) == len(original) && &both[0] == &original[0] {
		return nil
	}
	var st syscall.Stat_t
	if err := syscall.Stat(to, &st); err != nil {
		return err
	}
	run := t.apple()
	if _, err := run(ctx, chflags, unlocked, to); err != nil {
		return err
	}
	// ditto keeps the attributes and the owner; writing then replaces only the file's bytes
	temporary := filepath.Join(filepath.Dir(to), ".golden-"+filepath.Base(to))
	if _, err := run(ctx, "/usr/bin/ditto", to, temporary); err != nil {
		return err
	}
	err = os.WriteFile(temporary, both, 0)
	if err == nil {
		err = os.Rename(temporary, to)
	}
	if err != nil {
		return errors.Join(err, os.Remove(temporary))
	}
	if err := syscall.Chown(to, int(st.Uid), int(st.Gid)); err != nil {
		return err
	}
	if err := syscall.Chmod(to, uint32(st.Mode)&0o7777); err != nil {
		return err
	}
	if err := syscall.Chflags(to, int(st.Flags)); err != nil {
		return err
	}
	m.universal++
	return nil
}
