package apple27

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// An attach takes seconds. It is never killed for a stop: a killed hdiutil may leave the image attached with nobody to
// detach it. Detaching has its own time, inside what a job has for cleaning up.
const (
	attachTime = time.Minute
	detachTime = 30 * time.Second
)

// mounted attaches IMAGE read-only at a private place, gives its files to FN and detaches it, however FN ends. OPTIONS are
// more of hdiutil's.
func (m *Maker) mounted(ctx context.Context, rep *work.Report, image string, fn func(*os.Root) error, options ...string) error {
	a, err := m.attach(ctx, image, options...)
	if err != nil {
		return stopped(ctx, err)
	}
	rep.Run().Undo("detach "+image, a.detach) // when a fault in hao skips the line below
	err = context.Cause(ctx)
	if err == nil {
		var root *os.Root
		if root, err = os.OpenRoot(a.dir); err == nil {
			err = fn(root)
			root.Close()
		} else {
			err = failed("a macOS 27 image could not be read", err)
		}
	}
	return errors.Join(err, a.detach(context.WithoutCancel(ctx)))
}

// attached is an image this package attached.
type attached struct {
	runs     runner
	dir, dev string
	mu       sync.Mutex
	gone     bool
}

func (m *Maker) attach(ctx context.Context, image string, options ...string) (*attached, error) {
	bad := func(err error) error { return failed("a macOS 27 image could not be opened", err) }
	dir, err := os.MkdirTemp(m.c.Work, "mnt-")
	if err != nil {
		return nil, bad(err)
	}
	a := &attached{runs: m.c.runs, dir: dir, dev: dir}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attachTime)
	defer cancel()
	args := append([]string{"attach", "-readonly", "-nobrowse", "-noverify", "-noautoopen", "-mountpoint", dir, "-plist"}, options...)
	cmd := command(ctx, a.runs.hdiutil, append(args, image)...)
	var stderr tail
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var got struct {
		Entities []struct {
			Dev   string `plist:"dev-entry"`
			Mount string `plist:"mount-point"`
		} `plist:"system-entities"`
	}
	if err == nil {
		_, err = plist.Unmarshal(out, &got)
	}
	volume := false
	for _, e := range got.Entities {
		if a.dev == dir && e.Dev != "" {
			a.dev = e.Dev // the first is the image itself
		}
		volume = volume || e.Mount != ""
	}
	if err == nil && !volume {
		err = errors.New("it holds no volume that can be read")
	}
	if err != nil {
		_ = a.detach(context.Background()) // it may be attached all the same
		return nil, bad(fmt.Errorf("hdiutil attach %s: %w: %s", image, err, stderr.String()))
	}
	return a, nil
}

// detach detaches the image once; a second call does nothing. Spotlight or a backup may hold it for a moment.
func (a *attached) detach(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gone {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, detachTime)
	defer cancel()
	var err error
	for try := range 4 {
		args := []string{"detach", a.dev}
		if try == 3 {
			args = append(args, "-force") // it was only read
		}
		var out []byte
		if out, err = command(ctx, a.runs.hdiutil, args...).CombinedOutput(); err == nil {
			a.gone = true
			return os.Remove(a.dir) // the empty mount point
		}
		err = fmt.Errorf("hdiutil detach %s: %w: %s", a.dev, err, out)
		if a.dev == a.dir { // never attached
			a.gone = true
			return os.Remove(a.dir)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
		}
	}
	return err
}
