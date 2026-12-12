package root

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/diskio"
	"github.com/lythka/hao/core/work"
)

// Start asks for the administrator password with Run.Password, if macOS wants one, and starts the root helper. WHY is the
// line that says what it is for. The helper is there until Close, the end of the job or the end of the app, so one password
// is enough for the whole job. Nothing has been erased when Start fails.
func Start(run diskio.Session, why string) (diskio.Privileged, error) {
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return nil, notStarted("", err)
	}
	if os.Geteuid() == 0 {
		return nil, &work.Stop{What: "hao does not run as root", Why: "it asks for the password itself when it needs it", Left: untouched,
			Do: []string{"Start hao again without sudo."}}
	}
	return start(run, why, "/usr/bin/sudo", self)
}

// sudoTries is how often sudo may give up before it got an answer. A person can be away more than once; a sudo that cannot
// ask at all would go on for ever.
const sudoTries = 10

func start(run diskio.Session, why, sudo, self string) (diskio.Privileged, error) {
	// A crash of this process must not write its memory to a file while it holds the password.
	var core unix.Rlimit
	if unix.Getrlimit(unix.RLIMIT_CORE, &core) == nil {
		core.Cur = 0
		_ = unix.Setrlimit(unix.RLIMIT_CORE, &core)
	}
	var typed []byte // not yet taken by a sudo
	defer func() { wipe(typed) }()
	for try := 1; ; try++ {
		s, err := begin(sudo, self)
		if err != nil {
			return nil, notStarted("", err)
		}
		c, again, err := s.allow(run, why, &typed)
		if again && try < sudoTries {
			continue
		}
		if again {
			err = notStarted(s.text(), nil)
		}
		if err != nil {
			s.drop()
			return nil, err
		}
		return newClient(run, s, c), nil
	}
}

// process is sudo, and then the helper in its place.
type process struct {
	in    *os.File // the password, then the requests
	asks  chan struct{}
	hello chan *wire // the helper is there
	ended chan struct{}

	mu     sync.Mutex
	said   []byte // standard error
	heard  func(string)
	prompt []byte
}

// begin starts sudo without a terminal.
//
// -S: the password goes into sudo's standard input, a pipe that no other program can open. sudo reads it one byte at a time
// to the end of the line, so what follows is the helper's. -k: no ticket of an earlier sudo is used, and none is left that
// another program could use. -p: the prompt, on standard error, is how this process knows that sudo asks. It has a new
// random value each time, so no other text can be taken for it.
func begin(sudo, self string) (*process, error) {
	s := &process{asks: make(chan struct{}, 8), hello: make(chan *wire, 1), ended: make(chan struct{}), prompt: []byte("hao-asks-" + rand.Text() + ":")}
	var pipes [6]*os.File
	closeAll := func(fs ...*os.File) {
		for _, f := range fs {
			if f != nil {
				f.Close()
			}
		}
	}
	for i := 0; i < len(pipes); i += 2 {
		r, w, err := os.Pipe()
		if err != nil {
			closeAll(pipes[:]...)
			return nil, err
		}
		pipes[i], pipes[i+1] = r, w
	}
	cmd := exec.Command(sudo, "-k", "-S", "-p", string(s.prompt), "-u", "root", "--", self, rootCommand)
	cmd.Dir, cmd.Env = "/", []string{"PATH=" + systemPath, "LC_ALL=C"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipes[0], pipes[3], pipes[5]
	// A session of its own: sudo cannot write to the terminal the app draws on, and the terminal's end does not end the helper
	// before it has cleaned up.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err := cmd.Start()
	closeAll(pipes[0], pipes[3], pipes[5])
	if err != nil {
		closeAll(pipes[1], pipes[2], pipes[4])
		return nil, err
	}
	s.in = pipes[1]
	go func() {
		c := newWire(pipes[2], s.in)
		var r reply
		if c.next(&r) == nil && r.Kind == isHello {
			c.version = r.Version
			s.hello <- c
		}
	}()
	listened := make(chan struct{})
	go func() {
		defer close(listened)
		defer pipes[4].Close()
		s.listen(pipes[4])
	}()
	go func() {
		_ = cmd.Wait()
		select {
		case <-listened: // what sudo said last is why it ended
		case <-time.After(time.Second):
		}
		close(s.ended)
	}()
	return s, nil
}

// listen reads standard error: sudo's prompts, its reasons, and anything the helper says outside its messages.
func (s *process) listen(r io.Reader) {
	b := make([]byte, 4096)
	for {
		n, err := r.Read(b)
		s.mu.Lock()
		s.said = append(s.said, b[:n]...)
		for {
			before, after, found := bytes.Cut(s.said, s.prompt)
			if !found {
				break
			}
			s.said = append(before, after...)
			select {
			case s.asks <- struct{}{}:
			default:
			}
		}
		for s.heard != nil {
			line, rest, whole := bytes.Cut(s.said, []byte("\n"))
			if !whole {
				break
			}
			s.heard(plain(string(line)))
			s.said = rest
		}
		if len(s.said) > 64<<10 {
			s.said = s.said[len(s.said)-32<<10:]
		}
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (s *process) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.said)
}

// drop gives up on sudo. It is root's, so it cannot be signalled: without its input it ends by itself, or the helper does
// as soon as it starts. Only a Touch ID question can keep it longer, so nobody waits.
func (s *process) drop() { s.in.Close() }

// allow waits until the helper is there, and answers sudo when it asks. AGAIN: sudo gave up after some minutes while the
// person had not answered yet. The answer is in TYPED now and goes to a new sudo.
func (s *process) allow(run diskio.Session, why string, typed *[]byte) (c *wire, again bool, err error) {
	ctx, wrong, given := run.Context(), "", false
	for {
		select {
		case c := <-s.hello:
			if c.version != protocol {
				return nil, false, notStarted("hao was changed while it was open", nil)
			}
			if given {
				run.Accepted()
			}
			return c, false, nil
		case <-s.asks:
			for len(*typed) == 0 {
				if *typed, err = run.Password(ctx, why, wrong); err != nil {
					wipe(*typed)
					return nil, false, notGiven(ctx, err)
				}
				if len(*typed) == 0 || bytes.ContainsAny(*typed, "\r\n\x00") || len(*typed) > 1000 { // sudo would read another one
					wipe(*typed)
					*typed, wrong = nil, "That is not a password of this Mac."
				}
			}
			select {
			case <-s.ended:
				s.drop()
				return nil, true, nil
			default:
			}
			line := make([]byte, len(*typed)+1)
			line[copy(line, *typed)] = '\n'
			_, err := s.in.Write(line)
			wipe(line)
			if err != nil { // it gave up just now
				s.drop()
				return nil, true, nil
			}
			wipe(*typed)
			*typed, wrong, given = nil, "That password was not accepted.", true
		case <-s.ended:
			select {
			case <-s.asks: // it asked and gave up before this loop came round: the person is asked all the same
				s.asks <- struct{}{}
				continue
			default:
			}
			return nil, false, refused(s.text())
		case <-ctx.Done():
			return nil, false, notGiven(ctx, context.Cause(ctx))
		}
	}
}

// wipe is as good as Go can do: the bytes are gone, if not every copy a collector or the kernel made.
func wipe(b []byte) { clear(b) }

func notGiven(ctx context.Context, err error) error {
	s := &work.Stop{What: "the administrator password was not given", Left: untouched, Err: err,
		Do: []string{"Make the installer again when you are ready. The downloads are kept."}}
	if ctx.Err() != nil {
		s.What = "stopped before the administrator password was given"
		s.Err = errors.Join(context.Cause(ctx), err)
	}
	return s
}

// refused says why sudo ended, from what it said (in English: LC_ALL is C).
func refused(said string) error {
	switch {
	case strings.Contains(said, "incorrect password attempt"):
		return &work.Stop{What: "the administrator password was not accepted", Why: "it was wrong three times", Left: untouched, Err: errors.New(plain(said)),
			Do: []string{"Make the installer again and type the password you log in to this Mac with. The downloads are kept."}}
	case strings.Contains(said, "not in the sudoers"), strings.Contains(said, "not allowed to"), strings.Contains(said, "may not run sudo"):
		return &work.Stop{What: "this account may not erase a drive", Why: "it is not an administrator of this Mac", Left: untouched, Err: errors.New(plain(said)),
			Do: []string{"Log in with an administrator account and start hao there.", "Or let an administrator allow this account in System Settings, Users & Groups."}}
	}
	return notStarted(said, nil)
}

func notStarted(said string, err error) error {
	lines := strings.Split(strings.TrimSpace(said), "\n")
	s := &work.Stop{What: "hao could not become administrator", Why: plain(lines[len(lines)-1]), Left: untouched, Err: err,
		Do: []string{"Quit hao and start it again. The downloads are kept."}}
	if err == nil {
		s.Err = errors.New(plain(said))
	} else if s.Why == "" {
		s.Why = err.Error()
	}
	return s
}

// plain keeps what can be shown: no text from outside moves the app's cursor.
func plain(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n':
			return ' '
		case r < 0x20 || r >= 0x7f && r < 0xa0:
			return -1
		}
		return r
	}, s))
}

// plainLines sanitizes multi-line log output line-by-line, preserving leading
// indentation while stripping control characters that could move the app's cursor.
func plainLines(s string) []string {
	s = strings.TrimRight(s, "\r\n")
	if s == "" {
		return nil
	}
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		clean := strings.TrimRight(strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case r < 0x20 || r >= 0x7f && r < 0xa0:
				return -1
			}
			return r
		}, line), " ")
		out = append(out, clean)
	}
	return out
}
