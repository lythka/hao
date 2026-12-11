package root

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
	"github.com/lythka/hao/internal/plan/sys"
)

// protocol changes with every change of the messages: an app and a helper from two versions of hao do not talk.
const protocol = 5

const (
	maxLine = 8 << 20 // one message; the list of a Recovery's files is the longest
	maxData = 1 << 20 // raw bytes behind one message
)

// request is a message to the helper. These six are all there are.
type request struct {
	ID       int              `json:"id"` // which request it starts, or belongs to
	Op       string           `json:"op"`
	Erase    *eraseRequest    `json:"erase,omitempty"`
	Recovery *recoveryRequest `json:"recovery,omitempty"`
	Assemble *assembleRequest `json:"assemble,omitempty"`
	Size     int              `json:"size,omitempty"` // data: how many raw bytes follow the line
}

const (
	opErase    = "erase"
	opRecovery = "recovery"
	opAssemble = "assemble"
	opEject    = "eject"
	opData     = "data"   // the next bytes of the Recovery's files
	opCancel   = "cancel" // end the running request; it still answers
)

type eraseRequest struct {
	Disk    string          `json:"disk"`
	Expect  engine.Identity `json:"expect"`
	Minimum int64           `json:"minimum"`
	Sources []string        `json:"sources"`
	BootMB  int             `json:"boot_mb"`
}

type recoveryRequest struct {
	Files []sentFile `json:"files"` // their bytes follow in this order
}

type assembleRequest struct {
	KitDir       string   `json:"kit_dir"`
	LocalDir     string   `json:"local_dir"`
	VolGroup     string   `json:"volgroup"`
	Finish       []string `json:"finish,omitempty"`
	BaseCacheDir string   `json:"base_cache_dir,omitempty"`
}

type sentFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// reply is a message to the app.
type reply struct {
	ID      int           `json:"id,omitempty"`
	Kind    string        `json:"kind"`
	Version int           `json:"version,omitempty"`
	Text    string        `json:"text,omitempty"` // log: the line; progress: the phase
	Done    int64         `json:"done,omitempty"`
	Total   int64         `json:"total,omitempty"`
	Size    int           `json:"size,omitempty"`
	Volumes *jobs.Volumes `json:"volumes,omitempty"`
	Failed  *failure      `json:"failed,omitempty"`
	Span    *spanReply    `json:"span,omitempty"`
}

type spanReply struct {
	Substep   string        `json:"substep"`
	State     string        `json:"state"`
	StartNano int64         `json:"start_ns"`
	EndNano   int64         `json:"end_ns"`
	Metrics   *work.Metrics `json:"metrics,omitempty"`
}

const (
	isHello    = "hello"
	isLog      = "log"
	isProgress = "progress"
	isSpan     = "span"
	isData     = "data"
	isDone     = "done"
	isFailed   = "failed"
)

// failure is a work.Stop on its way to the app.
type failure struct {
	What   string   `json:"what"`
	Why    string   `json:"why,omitempty"`
	Left   string   `json:"left,omitempty"`
	Do     []string `json:"do,omitempty"`
	Detail string   `json:"detail,omitempty"`
}

// errNotOurs is all that is ever said about a message that could not be read. What was in it is not repeated: if sudo left
// the password in the pipe, this is where it would turn up.
var errNotOurs = errors.New("a message that is not hao's")

// wire is one end of the pipes: JSON lines, some followed by raw bytes.
type wire struct {
	r       *bufio.Reader
	version int // the other side's, from its hello

	mu sync.Mutex
	w  io.Writer
}

func newWire(r io.Reader, w io.Writer) *wire {
	return &wire{r: bufio.NewReaderSize(r, 64<<10), w: w}
}

func (c *wire) send(m any, data []byte) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(line) >= maxLine {
		return errors.New("a message is too long")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.w.Write(append(line, '\n')); err != nil {
		return err
	}
	if len(data) > 0 {
		_, err = c.w.Write(data)
	}
	return err
}

// next reads one line into M. io.EOF means that the other side is gone.
func (c *wire) next(m any) error {
	var line []byte
	for {
		part, err := c.r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxLine {
			return errNotOurs
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if len(line) > 0 && err == io.EOF {
				return errNotOurs
			}
			return err
		}
		break
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	if d.Decode(m) != nil {
		return errNotOurs
	}
	if _, err := d.Token(); err != io.EOF {
		return errNotOurs
	}
	return nil
}

// data reads the N raw bytes behind a message.
func (c *wire) data(n int) ([]byte, error) {
	if n < 1 || n > maxData {
		return nil, errNotOurs
	}
	b := make([]byte, n)
	_, err := io.ReadFull(c.r, b)
	return b, err
}

var diskName = regexp.MustCompile(`^disk[0-9]{1,4}$`)

const (
	minBootMB  = 256
	maxBootMB  = 16384
	maxSources = 64
)

// check refuses a request the app would never send.
func (q *eraseRequest) check() error {
	switch {
	case q == nil:
		return errors.New("no drive is named")
	case !diskName.MatchString(q.Disk):
		return errors.New("not a whole disk name (diskN)")
	case q.Expect.Path == "" || q.Expect.Size <= 0:
		return errors.New("the drive that was confirmed is not described")
	case q.Minimum < 0:
		return errors.New("the smallest size is negative")
	case q.BootMB < minBootMB || q.BootMB > maxBootMB:
		return fmt.Errorf("a startup partition of %d MB", q.BootMB)
	case len(q.Sources) > maxSources:
		return errors.New("too many folders to look at")
	}
	for _, s := range q.Sources {
		if !path.IsAbs(s) || path.Clean(s) != s || strings.ContainsAny(s, "\x00\n") {
			return errors.New("a folder to look at is not a plain absolute path")
		}
	}
	return nil
}
