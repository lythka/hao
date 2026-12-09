package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

const unixNoFollow = unix.O_NOFOLLOW

// Volume is one volume of the image, or the folder of the staged files: entered, and for ditto, which takes no
// descriptor, the path it is mounted at.
type Volume struct {
	Root *os.Root
	Path string

	top *os.File
}

// enter opens the volume's top folder once.
func (v *Volume) enter() error {
	if v.top != nil {
		return nil
	}
	if v.Root == nil {
		return errors.New("a fault in hao: a volume that was not opened")
	}
	top, err := vol.Top(v.Root)
	v.top = top
	return err
}

func (v *Volume) leave() {
	if v.top != nil {
		v.top.Close()
		v.top = nil
	}
}

// node is REL of the volume, reached without a link.
func (v *Volume) node(rel string) (vol.Node, error) { return vol.Inside(v.top, rel) }

// readFile reads the plain file REL, at most LIMIT bytes long.
func (v *Volume) readFile(rel string, limit int64) ([]byte, error) {
	if err := v.enter(); err != nil {
		return nil, err
	}
	n, err := v.node(rel)
	if err != nil {
		return nil, err
	}
	defer n.Close()
	f, err := n.OpenFile()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return vol.ReadAll(f, limit)
}

// hashOpen hashes F from its start to its end; COUNT gets the bytes. The file has to be as long as it was when opened.
func hashOpen(ctx context.Context, f *os.File, count func(int64)) (string, int64, error) {
	st, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var total int64
	for {
		if err := context.Cause(ctx); err != nil {
			return "", total, err
		}
		n, err := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			total += int64(n)
			if count != nil {
				count(int64(n))
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", total, err
		}
	}
	if total != st.Size() {
		return "", total, fmt.Errorf("%d bytes were read of a file of %d", total, st.Size())
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

// hashAt is the sha256 of the plain file at N; "" when N is missing, a link, a folder or anything else, as livepatch.py
// takes a file's sha256 only of a file.
func hashAt(ctx context.Context, n vol.Node, count func(int64)) (string, error) {
	kind, err := n.Kind()
	if err != nil || kind != unix.S_IFREG {
		return "", err
	}
	f, err := n.OpenFile()
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, _, err := hashOpen(ctx, f, count)
	return sum, err
}

// firmlinks are the folders the System's own usr/share/firmlinks puts on Data; known is false when it has no such file.
func firmlinks(system *Volume) (links []string, known bool, err error) {
	data, err := system.readFile("usr/share/firmlinks", 1<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("the image's usr/share/firmlinks cannot be read: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, _, _ := strings.Cut(line, "\t")
		links = append(links, strings.Trim(name, "/"))
	}
	slices.Sort(links)
	return slices.Compact(links), true, nil
}
