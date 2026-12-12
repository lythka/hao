package root

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/diskio"
	"github.com/lythka/hao/core/work"
)

// patience is how long a helper that was told to stop may take to put everything back: a partition map written to its end,
// or an image detached with force. The job's own cleanup has 45 seconds.
const patience = 40 * time.Second

// client is the app's side: work.Privileged.
type client struct {
	run   diskio.Session
	proc  *process
	wire  *wire
	tools runner

	one     sync.Mutex // one request at a time
	last    int
	answers chan answer
	image   *drives // an image file is erased here, without the helper

	close  sync.Once
	closed error
}

type answer struct {
	reply
	data []byte
}

func newClient(run diskio.Session, s *process, c *wire) *client {
	log := func(t string) {
		for _, line := range plainLines(t) {
			run.Log(work.Info, line)
		}
	}
	p := &client{run: run, proc: s, wire: c, tools: system(log), answers: make(chan answer)}
	s.mu.Lock()
	s.said, s.heard = nil, func(t string) { run.Log(work.Warn, t) }
	s.mu.Unlock()
	go func() { // ends with the helper
		defer close(p.answers)
		for {
			var a answer
			if c.next(&a.reply) != nil {
				return
			}
			if a.Kind == isData {
				var err error
				if a.data, err = c.data(a.Size); err != nil {
					return
				}
			}
			if a.Kind == isLog {
				log(a.Text)
				continue
			}
			p.answers <- a
		}
	}()
	run.Undo("ending hao's administrator helper", func(context.Context) error { return p.Close() })
	return p
}

// Close ends the helper and waits until it has put back what it changed.
func (p *client) Close() error {
	p.close.Do(func() {
		p.proc.in.Close()
		go func() { // nobody asks any more: what the helper still says must not hold it up
			for range p.answers {
			}
		}()
		select {
		case <-p.proc.ended:
		case <-time.After(patience):
			p.closed = &work.Stop{What: "hao's administrator helper is still cleaning up", Left: "it ends by itself",
				Do: []string{"Wait a minute before you unplug the drive."}}
		}
	})
	return p.closed
}

var errHelperGone = errors.New("the administrator helper ended")

// ask sends Q and waits for its answer. FEED sends what belongs to it; HEAR gets progress and data. When CTX ends, the
// helper is told, and still answers: only then is everything put back.
func (p *client) ask(ctx context.Context, q request, feed func(context.Context, int) error, hear func(answer) error) (reply, error) {
	p.one.Lock()
	defer p.one.Unlock()
	if err := context.Cause(ctx); err != nil {
		return reply{}, err
	}
	p.last++
	q.ID = p.last
	if p.wire.send(q, nil) != nil {
		return reply{}, errHelperGone
	}
	fed := make(chan error, 1)
	feeding, stopFeeding := context.WithCancel(ctx)
	defer stopFeeding()
	if feed == nil {
		feed = func(context.Context, int) error { return nil }
	}
	go func() { fed <- feed(feeding, q.ID) }()
	var mine error // a failure on this side: the helper is told to stop, and this is what is reported
	var late <-chan time.Time
	cancel := func(err error) {
		if late == nil {
			mine, late = err, time.After(patience)
			stopFeeding()
			go func() { _ = p.wire.send(request{ID: q.ID, Op: opCancel}, nil) }()
		}
	}
	stopped, feeder := ctx.Done(), (<-chan error)(fed)
	for {
		select {
		case <-stopped:
			stopped = nil
			cancel(context.Cause(ctx))
		case err := <-feeder:
			feeder = nil
			if err != nil {
				cancel(err)
			}
		case <-late:
			return reply{}, errors.Join(mine, errors.New("the administrator helper did not answer"))
		case a, ok := <-p.answers:
			if !ok {
				return reply{}, errors.Join(mine, errHelperGone)
			}
			if a.ID != q.ID {
				continue
			}
			if a.Kind != isDone && a.Kind != isFailed {
				if hear != nil && mine == nil {
					if err := hear(a); err != nil {
						cancel(err)
					}
				}
				continue
			}
			stopFeeding()
			if feeder != nil {
				<-feeder
			}
			if mine == nil && a.Kind == isFailed {
				return reply{}, a.Failed.stop(nil)
			}
			if mine != nil && a.Failed != nil {
				return reply{}, a.Failed.stop(mine)
			}
			return a.reply, mine
		}
	}
}

// stop is the helper's failure for a person. CAUSE is what made this side stop it.
func (f *failure) stop(cause error) *work.Stop {
	if f == nil {
		return &work.Stop{What: "a part of hao failed", Err: cause}
	}
	s := &work.Stop{What: plain(f.What), Why: plain(f.Why), Left: plain(f.Left), Err: cause}
	for _, d := range f.Do {
		s.Do = append(s.Do, plain(d))
	}
	if f.Detail != "" {
		s.Err = errors.Join(cause, errors.New(f.Detail))
	}
	return s
}

// Erase implements work.Privileged.
func (p *client) Erase(ctx context.Context, t diskio.Target, bootMB int) (diskio.Volumes, error) {
	var none diskio.Volumes
	if t.Policy != diskio.External {
		return none, notErased("hao erases only an external drive here", nil)
	}
	q := &eraseRequest{Disk: t.Disk, Expect: t.Expect, Minimum: t.Minimum, Sources: []string{}, BootMB: bootMB}
	for _, s := range t.Sources {
		abs, err := filepath.Abs(s)
		if err != nil {
			return none, notErased("a folder of hao could not be found", err)
		}
		q.Sources = append(q.Sources, abs)
	}
	var vols diskio.Volumes
	if t.Image != "" {
		p.one.Lock()
		defer p.one.Unlock()
		p.image = onImage(p.tools, t.Image)
		var err error
		if vols, err = p.image.erase(ctx, q); err != nil {
			return none, err
		}
	} else {
		// The helper decides. This check is for the person: it is quicker, and nothing was asked of root yet.
		if why := confirmed(p.tools)(ctx, q); why != "" {
			if err := context.Cause(ctx); err != nil {
				return none, &work.Stop{What: "erasing the USB drive was stopped", Left: untouched, Err: err}
			}
			return none, notErased(why, nil)
		}
		r, err := p.ask(ctx, request{Op: opErase, Erase: q}, nil, nil)
		if err == nil && r.Volumes == nil {
			err = errNotOurs
		}
		if err != nil {
			return none, unsure(ctx, err, "the USB drive could not be erased", holdsNone)
		}
		vols = *r.Volumes
	}
	for _, v := range []diskio.Volume{vols.EFI, vols.Boot, vols.Kit} {
		if err := unix.Access(v.Mount, unix.W_OK); err != nil {
			return none, &work.Stop{What: "the erased USB drive cannot be written to", Why: v.Device + " does not belong to this account",
				Left: "the drive is erased and holds no installer", Do: []string{"Make the installer again. The downloads are kept."}, Err: err}
		}
	}
	return vols, nil
}

// unsure gives an error without words of its own some: the helper is gone, or did not answer.
func unsure(ctx context.Context, err error, what, left string) error {
	var s *work.Stop
	if errors.As(err, &s) {
		return err
	}
	s = &work.Stop{What: what, Why: "hao's administrator helper ended before it was done", Left: left, Err: err,
		Do: []string{"Quit hao, start it again and make the installer again. The downloads are kept."}}
	if ctx.Err() != nil {
		s.What, s.Why = what+": stopped", ""
	}
	return s
}

// Eject implements work.Privileged.
func (p *client) Eject(ctx context.Context, t diskio.Target) error {
	if t.Image != "" {
		p.one.Lock()
		defer p.one.Unlock()
		if p.image == nil {
			return (&drives{}).eject(ctx)
		}
		return p.image.eject(ctx)
	}
	_, err := p.ask(ctx, request{Op: opEject}, nil, nil)
	if err != nil {
		return unsure(ctx, err, "the USB drive was not ejected", "the installer is written. The drive is still in use")
	}
	return nil
}

// Recovery implements work.Privileged. The files are read here, with this user's rights, and their bytes sent: the helper
// opens no path of the user. The result comes back the same way, into a file this process makes.
func (p *client) Recovery(ctx context.Context, req diskio.RecoveryRequest, rep *work.Report) (err error) {
	const left = "the Recovery is not on the drive"
	fail := func(why string, err error) error {
		return &work.Stop{What: "the installer's Recovery could not be prepared", Why: why, Left: left, Err: err,
			Do: []string{"Make the installer again. The downloads are kept."}}
	}
	out, err := os.OpenFile(req.Out, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fail("its file could not be made", err)
	}
	defer func() {
		if err = errors.Join(err, out.Close()); err != nil {
			_ = os.Remove(req.Out)
		}
	}()
	list, err := p.collect(req)
	if err != nil {
		return fail("a file it needs could not be read", err)
	}
	q := &recoveryRequest{}
	for _, f := range list {
		q.Files = append(q.Files, f.sentFile)
	}
	rep.Phases(phases)
	phase, size, got := "", int64(0), int64(0)
	_, err = p.ask(ctx, request{Op: opRecovery, Recovery: q}, func(ctx context.Context, id int) error { return p.feed(ctx, id, list) }, func(a answer) error {
		switch a.Kind {
		case isProgress:
			if a.Text != phase {
				phase = a.Text
				rep.Phase(plain(phase), a.Total)
			}
			if a.Total > 0 {
				rep.Set(a.Done, a.Total)
			}
			if phase == phaseSave {
				size = a.Total
			}
		case isData:
			n, err := out.Write(a.data)
			got += int64(n)
			rep.Add(int64(n))
			return err
		}
		return nil
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return unsure(ctx, err, "preparing the installer's Recovery", left)
	case err != nil:
		var s *work.Stop
		if errors.As(err, &s) {
			return err
		}
		return fail(reason(err), err)
	case got == 0 || got != size:
		return fail("it did not arrive whole", fmt.Errorf("%d of %d bytes", got, size))
	}
	return errors.Join(out.Chmod(0o644), out.Sync())
}

// localFile is a file of this user's and the name it is sent under.
type localFile struct {
	sentFile
	path string
}

// collect lists what the Recovery is made of. Overlays hold files and folders; a link in one is a fault, or somebody's trap.
func (p *client) collect(req diskio.RecoveryRequest) ([]localFile, error) {
	var list []localFile
	add := func(name, file string) error {
		info, err := os.Stat(file)
		if err == nil && !info.Mode().IsRegular() {
			err = fmt.Errorf("%s is not a file", file)
		}
		if err == nil {
			list = append(list, localFile{sentFile{name, info.Size()}, file})
		}
		return err
	}
	if err := add(baseFile, req.BaseSystem); err != nil {
		return nil, err
	}
	for i, o := range req.Overlays {
		as := fmt.Sprintf("overlays/%d/", i)
		if err := add(as+"manifest.json", filepath.Join(o, "manifest.json")); err != nil {
			return nil, err
		}
		top := filepath.Join(o, "files")
		if _, err := os.Lstat(top); errors.Is(err, fs.ErrNotExist) { // folders and links only
			continue
		}
		err := filepath.WalkDir(top, func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("%s is not a file", file)
			}
			rel, err := filepath.Rel(o, file)
			if err != nil {
				return err
			}
			return add(as+filepath.ToSlash(rel), file)
		})
		if err != nil {
			return nil, err
		}
	}
	return list, nil
}

// feed sends the files' bytes, exactly as many as the list says.
func (p *client) feed(ctx context.Context, id int, list []localFile) error {
	block := make([]byte, maxData)
	one := func(f localFile) error {
		r, err := os.Open(f.path)
		if err != nil {
			return err
		}
		defer r.Close()
		for left := f.Size; left > 0; {
			if err := context.Cause(ctx); err != nil {
				return err
			}
			n, err := io.ReadFull(r, block[:min(left, maxData)])
			if err != nil {
				return fmt.Errorf("%s changed while it was read", f.path)
			}
			if p.wire.send(request{ID: id, Op: opData, Size: n}, block[:n]) != nil {
				return errHelperGone
			}
			left -= int64(n)
		}
		return nil
	}
	for _, f := range list {
		if err := one(f); err != nil {
			return err
		}
	}
	return nil
}

// Assemble implements work.Assembler: asks the root helper to assemble a staged kit into an image file LOCAL/target.img.
func (p *client) Assemble(ctx context.Context, req diskio.AssembleRequest, rep *work.Report) error {
	kitAbs, err1 := filepath.Abs(req.KitDir)
	localAbs, err2 := filepath.Abs(req.LocalDir)
	vgAbs, err3 := filepath.Abs(req.VolGroup)
	var baseCacheAbs string
	var err4 error
	if req.BaseCacheDir != "" {
		baseCacheAbs, err4 = filepath.Abs(req.BaseCacheDir)
	}
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: untouched, Err: err}
	}
	q := &assembleRequest{
		KitDir:   filepath.Clean(kitAbs),
		LocalDir: filepath.Clean(localAbs),
		VolGroup: filepath.Clean(vgAbs),
		Finish:   append([]string{}, req.Finish...),
	}
	if baseCacheAbs != "" {
		q.BaseCacheDir = filepath.Clean(baseCacheAbs)
	}
	if err := q.check(); err != nil {
		return &work.Stop{What: "the image could not be assembled", Why: err.Error(), Left: untouched, Err: err}
	}
	phase := ""
	_, err := p.ask(ctx, request{Op: opAssemble, Assemble: q}, nil, func(a answer) error {
		switch {
		case a.Kind == isProgress && rep != nil:
			if a.Text != phase {
				phase = a.Text
				rep.Phase(plain(phase), a.Total)
			}
			if a.Total > 0 {
				rep.Set(a.Done, a.Total)
			}
		case a.Kind == isSpan && a.Span != nil && rep != nil:
			rep.RecordSpan(work.Span{
				Substep: plain(a.Span.Substep),
				State:   parseState(a.Span.State),
				Start:   time.Unix(0, a.Span.StartNano),
				At:      time.Unix(0, a.Span.EndNano),
				Metrics: a.Span.Metrics,
			})
		}
		return nil
	})
	if err != nil {
		return unsure(ctx, err, "assembling the macOS 27 image failed", "nothing on any disk was changed")
	}
	return nil
}

func parseState(s string) work.State {
	switch s {
	case "done":
		return work.Done
	case "kept":
		return work.Kept
	case "failed":
		return work.Failed
	case "stopped":
		return work.Stopped
	case "running":
		return work.Running
	case "paused":
		return work.Paused
	default:
		return work.Waiting
	}
}
