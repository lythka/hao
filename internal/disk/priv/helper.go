// Package root does what needs an administrator on the Mac that makes the installer: it erases the USB drive and prepares
// the installer's Recovery. The app starts one helper for a whole job, the same binary through sudo, and talks to it over
// two pipes (protocol.go). The helper knows three requests. It opens no file that a request names, runs nothing but macOS's
// own tools, and ends when the app does.
//
// cmd's main calls Handle before anything else.
package root

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"runtime/debug"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/work"
)

const (
	rootCommand = "__root"
	systemPath  = "/usr/bin:/bin:/usr/sbin:/sbin"
)

// Handle runs the root helper if this process was started as one, and returns its exit code. main calls it first, before it
// reads flags, files or the terminal.
func Handle() (code int, handled bool) { return handle(confirmed) }

// rule says why a drive may not be erased. ALSO are folders that must not be on it.
type rule func(run runner, also ...string) func(context.Context, *eraseRequest) string

func handle(erasable rule) (code int, handled bool) {
	if len(os.Args) != 2 || os.Args[1] != rootCommand {
		return 0, false
	}
	uid, err := allowed(os.Getuid(), os.Geteuid(), os.Getenv("SUDO_UID"), os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hao:", err)
		return 2, true
	}
	home, err := user.LookupId(strconv.Itoa(uid))
	gid, gerr := strconv.Atoi(home.Gid)
	self, e := os.Executable()
	if err = errors.Join(err, gerr, e); err != nil {
		fmt.Fprintln(os.Stderr, "hao:", err)
		return 2, true
	}
	return serve(func(h *helper) {
		// serve cleared the environment. The user root works for, as sudo said and allowed checked, is what the checks of
		// that user's folders read (work/kit/files, work/place, work/kdk, work/detect): a kit in the user's home is theirs.
		os.Setenv("SUDO_UID", strconv.Itoa(uid))
		h.drives = &drives{run: h.run, owner: uid, root: true, refuse: erasable(h.run, home.HomeDir, self), hold: openDisk, enter: openVolume, pause: sleep}
		h.assemble = newAssembler(uid, gid, nil)
	}), true
}

// allowed says for whom this process is the root helper. Only sudo, started by the app, makes it one.
func allowed(uid, euid int, sudoUID string, in, out *os.File) (int, error) {
	by, err := strconv.Atoi(sudoUID)
	if uid != 0 || euid != 0 || err != nil || by <= 0 {
		return 0, errors.New("this is a part of hao that the app starts by itself")
	}
	for _, f := range []*os.File{in, out} {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			return 0, errors.New("this is a part of hao that only the app can talk to")
		}
	}
	return by, nil
}

// errAppGone is why a request ended that nobody stopped.
var errAppGone = errors.New("hao ended")

// helper is the root side: one request at a time, for as long as the app is there.
type helper struct {
	wire     *wire
	run      runner
	drives   *drives
	recovery *recovery
	assemble *assembler
	now      *running
}

// running is a request being worked on.
type running struct {
	id     int
	cancel context.CancelCauseFunc
	left   int64 // how many bytes the app has yet to send
	data   chan []byte
	done   chan struct{} // the work has ended: the next request may come
	told   chan struct{} // and so was the app
}

// serve is the helper's whole life. SET fills in what it works with.
func serve(set func(*helper)) int {
	os.Clearenv()
	os.Setenv("PATH", systemPath)
	_ = os.Chdir("/")
	unix.Umask(0o022) // what overlay writes in the Recovery without a mode of its own; the folder above it is closed
	// An app that was killed leaves a broken pipe. Writing to it must be an error and not the end of this process: there may
	// be an image to detach.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	h := &helper{wire: newWire(os.Stdin, os.Stdout)}
	h.run = system(func(s string) { h.tell(reply{Kind: isLog, Text: s}) })
	set(h)
	if h.recovery == nil {
		h.recovery = newRecovery(h.run, nil, nil)
	}
	return h.listen(ctx)
}

func (h *helper) tell(r reply) { _ = h.wire.send(r, nil) } // an app that is gone is noticed at the other pipe

type message struct {
	request
	data []byte
	err  error
}

// listen takes requests until the app closes the pipe, dies, or says something the helper does not know. Then whatever runs
// is stopped, and what it made is put back.
func (h *helper) listen(ctx context.Context) int {
	h.tell(reply{Kind: isHello, Version: protocol})
	said, quit := make(chan message), make(chan struct{})
	defer close(quit)
	go func() {
		for {
			var m message
			if m.err = h.wire.next(&m.request); m.err == nil && m.Op == opData {
				m.data, m.err = h.wire.data(m.Size)
			}
			select {
			case said <- m:
			case <-quit:
				return
			}
			if m.err != nil {
				return
			}
		}
	}()
	code := 0
	for code == 0 {
		select {
		case <-ctx.Done():
			code = 1
		case m := <-said:
			if m.err == io.EOF {
				return h.end(0)
			}
			if err := m.err; err != nil || !h.take(m) {
				code = 2
			}
		}
	}
	return h.end(code)
}

func (h *helper) end(code int) int {
	if h.now != nil {
		h.now.cancel(errAppGone)
		<-h.now.told
	}
	h.drives.release()
	return code
}

func (h *helper) busy() bool {
	if h.now == nil {
		return false
	}
	select {
	case <-h.now.done:
		return false
	default:
		return true
	}
}

// take does what M says, and reports whether the helper knows it.
func (h *helper) take(m message) bool {
	switch m.Op {
	case opCancel:
		if h.now != nil && h.now.id == m.ID {
			h.now.cancel(work.ErrStopped)
		}
		return true
	case opData:
		if !h.busy() || h.now.id != m.ID { // sent before the app heard that the request had failed
			return true
		}
		if h.now.left -= int64(len(m.data)); h.now.left < 0 { // nobody would read it
			return false
		}
		select {
		case h.now.data <- m.data:
		case <-h.now.done:
		}
		return true
	case opErase, opRecovery, opAssemble, opEject:
		if h.busy() || m.ID <= 0 || h.now != nil && m.ID <= h.now.id ||
			(m.Erase != nil) != (m.Op == opErase) || (m.Recovery != nil) != (m.Op == opRecovery) ||
			(m.Assemble != nil) != (m.Op == opAssemble) || m.Size != 0 {
			return false
		}
		h.start(m.request)
		return true
	}
	return false
}

func (h *helper) start(q request) {
	ctx, cancel := context.WithCancelCause(context.Background())
	n := &running{id: q.ID, cancel: cancel, data: make(chan []byte), done: make(chan struct{}), told: make(chan struct{})}
	if q.Recovery != nil {
		for _, f := range q.Recovery.Files {
			n.left += max(0, min(f.Size, maxBytes))
		}
	}
	h.now = n
	go func() {
		defer close(n.told)
		answer := reply{ID: q.ID, Kind: isDone}
		vols, err := h.work(ctx, n, q)
		if err != nil {
			answer.Kind, answer.Failed = isFailed, failed(err)
		} else if q.Op == opErase {
			answer.Volumes = &vols
		}
		cancel(nil)
		close(n.done)
		h.tell(answer)
	}()
}

func (h *helper) work(ctx context.Context, n *running, q request) (vols diskio.Volumes, err error) {
	defer func() { // what was attached and mounted has been let go of by the time this runs
		if p := recover(); p != nil {
			err = fmt.Errorf("a fault in hao: %v\n%s", p, debug.Stack())
		}
	}()
	switch q.Op {
	case opErase:
		return h.drives.erase(ctx, q.Erase)
	case opEject:
		return vols, h.drives.eject(ctx)
	case opAssemble:
		if h.assemble == nil {
			h.assemble = newAssembler(0, 0, nil)
		}
		a := *h.assemble
		a.progress = func(phase string, done, total int64) {
			h.tell(reply{ID: q.ID, Kind: isProgress, Text: phase, Done: done, Total: total})
		}
		a.span = func(s work.Span) {
			h.tell(reply{ID: q.ID, Kind: isSpan, Span: &spanReply{
				Substep:   s.Substep,
				State:     s.State.String(),
				StartNano: s.Start.UnixNano(),
				EndNano:   s.At.UnixNano(),
				Metrics:   s.Metrics,
			}})
		}
		a.log = func(s string) { h.tell(reply{Kind: isLog, Text: s}) }
		return vols, a.make(ctx, q.Assemble)
	}
	r := *h.recovery
	r.progress = func(phase string, done, total int64) {
		h.tell(reply{ID: q.ID, Kind: isProgress, Text: phase, Done: done, Total: total})
	}
	r.log = func(s string) { h.tell(reply{Kind: isLog, Text: s}) }
	return vols, r.make(ctx, q.Recovery, &sent{ctx: ctx, from: n.data}, func(f io.Reader, size int64) error {
		return h.give(ctx, q.ID, f) // the app knows SIZE from the progress
	})
}

// give sends F to the app.
func (h *helper) give(ctx context.Context, id int, f io.Reader) error {
	block := make([]byte, maxData)
	for {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		n, err := io.ReadFull(f, block)
		if n > 0 {
			if err := h.wire.send(reply{ID: id, Kind: isData, Size: n}, block[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// sent reads the bytes of the app's data messages.
type sent struct {
	ctx  context.Context
	from <-chan []byte
	rest []byte
}

func (s *sent) Read(b []byte) (int, error) {
	if len(s.rest) == 0 {
		select {
		case s.rest = <-s.from:
		case <-s.ctx.Done():
			return 0, context.Cause(s.ctx)
		}
	}
	n := copy(b, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

func failed(err error) *failure {
	var s *work.Stop
	if !errors.As(err, &s) {
		return &failure{What: "a part of hao failed", Why: "this is a fault in hao", Detail: err.Error()}
	}
	f := &failure{What: s.What, Why: s.Why, Left: s.Left, Do: s.Do}
	if s.Err != nil {
		f.Detail = s.Err.Error()
	}
	return f
}
