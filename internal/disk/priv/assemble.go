package root

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/work"
)

// AssembleFinishKinds lists the allowed deferred finish operations for root image assembly.
var AssembleFinishKinds = []string{"firmlinks", "snapshot"}

// AssembleHooks delivers streaming log, progress, and span telemetry from an AssembleHandler
// back to the privileged helper's wire protocol.
type AssembleHooks struct {
	Say      func(string)
	Progress func(phase string, done, total int64)
	Span     func(work.Span)
}

// AssembleHandler executes a validated image-file assembly request inside the root helper.
// cmd/hao-app registers the plan-layer handler before calling Handle().
type AssembleHandler func(ctx context.Context, req diskio.AssembleRequest, hooks AssembleHooks) error

var (
	assembleHandlerMu sync.RWMutex
	assembleHandler   AssembleHandler
)

// SetAssembleHandler registers the plan-layer image assembly callback used by Handle().
func SetAssembleHandler(fn AssembleHandler) {
	assembleHandlerMu.Lock()
	assembleHandler = fn
	assembleHandlerMu.Unlock()
}

func currentAssembleHandler() AssembleHandler {
	assembleHandlerMu.RLock()
	fn := assembleHandler
	assembleHandlerMu.RUnlock()
	return fn
}

func (q *assembleRequest) check() error {
	if q == nil {
		return errors.New("no assembly request")
	}
	for name, p := range map[string]string{"kit": q.KitDir, "local": q.LocalDir, "volgroup": q.VolGroup} {
		if p == "" || !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\x00\n") {
			return fmt.Errorf("%s path is not a plain absolute path", name)
		}
	}
	if q.BaseCacheDir != "" {
		if !path.IsAbs(q.BaseCacheDir) || path.Clean(q.BaseCacheDir) != q.BaseCacheDir || strings.ContainsAny(q.BaseCacheDir, "\x00\n") {
			return errors.New("base_cache_dir path is not a plain absolute path")
		}
	}
	for _, k := range q.Finish {
		if !slices.Contains(AssembleFinishKinds, k) {
			return fmt.Errorf("unknown finish kind %q", k)
		}
	}
	if slices.Contains(q.Finish, "firmlinks") && !slices.Contains(q.Finish, "snapshot") {
		return errors.New("firmlinks finish requires snapshot finish")
	}
	return nil
}

// assembler runs image assembly into LOCAL/target.img inside the root helper.
// It never renders a Disk target; only an image file can be written.
type assembler struct {
	owner    int
	gid      int
	handler  AssembleHandler
	log      func(string)
	progress func(phase string, done, total int64)
	span     func(work.Span)
}

func newAssembler(owner, gid int, handler AssembleHandler) *assembler {
	return &assembler{owner: owner, gid: gid, handler: handler}
}

func (a *assembler) say(s string) {
	if a.log != nil {
		a.log(s)
	}
}

func (a *assembler) stepProgress(phase string, done, total int64) {
	if a.progress != nil {
		a.progress(phase, done, total)
	}
}

func (a *assembler) recordSpan(s work.Span) {
	if a.span != nil {
		a.span(s)
	}
}

func (a *assembler) make(ctx context.Context, q *assembleRequest) error {
	if err := q.check(); err != nil {
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	// Hand back ownership of LOCAL (same filesystem only, never crossing a mount or following a link) on exit so the
	// invoking user can bundle target.img, read build.json, and remove temporary work files after success or failure.
	if a.owner > 0 {
		defer chownTree(q.LocalDir, a.owner, a.gid, os.Lchown)
		if q.BaseCacheDir != "" {
			defer chownTree(q.BaseCacheDir, a.owner, a.gid, os.Lchown)
		}
	}
	fn := a.handler
	if fn == nil {
		fn = currentAssembleHandler()
	}
	if fn == nil {
		err := errors.New("no image assembly handler registered")
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: "nothing on any disk was changed", Err: err}
	}
	req := diskio.AssembleRequest{
		KitDir:       q.KitDir,
		LocalDir:     q.LocalDir,
		VolGroup:     q.VolGroup,
		Finish:       append([]string(nil), q.Finish...),
		BaseCacheDir: q.BaseCacheDir,
	}
	return fn(ctx, req, AssembleHooks{
		Say:      a.say,
		Progress: a.stepProgress,
		Span:     a.recordSpan,
	})
}

// chownTree sets UID:GID on ROOT and every entry below it on the same filesystem device, without following symlinks or
// crossing into mounted volumes (in case a failed run left a mount behind).
func chownTree(root string, uid, gid int, lchown func(string, int, int) error) {
	top, err := os.Lstat(root)
	if err != nil {
		return
	}
	topStat, ok := top.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	topDev := topStat.Dev
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, lerr := os.Lstat(p)
		if lerr != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Dev != topDev {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		_ = lchown(p, uid, gid)
		return nil
	})
}
