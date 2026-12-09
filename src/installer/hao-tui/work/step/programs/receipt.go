package programs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
	"golang.org/x/sys/unix"
)

const core = "System/Library/CoreServices"
const control = "golden-gate-control-center-guards"
const identities = "golden-gate-native-identities"

// Receipt verifies installed bytes before publishing the producer's diagnostic JSON on System.
func Receipt(ctx context.Context, sys *os.Root, recipe string, data []byte) error {
	var r struct {
		Path, SHA256, List string
		ListHash           string `json:"list_sha256"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	var p, want string
	switch recipe {
	case control:
		p, want = r.Path, r.SHA256
		if p != core+"/ControlCenter.app/Contents/MacOS/ControlCenter" {
			return errors.New("unexpected Control Center receipt path")
		}
	case identities:
		p, want = r.List, r.ListHash
		if p != "usr/lib/hao/native-identities" {
			return errors.New("unexpected inventory receipt path")
		}
	default:
		return errors.New("unknown program receipt")
	}
	call := patch.LateCall{Name: "installed.check", Args: map[string]any{"paths": []any{p}, "sha256": []any{want}}}
	if _, err := Verify(call, func(p string) (string, error) {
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
	}); err != nil {
		return err
	}
	root, err := vol.Top(sys)
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := vol.Enter(root, core)
	if err != nil {
		return err
	}
	defer dir.Close()
	d := int(dir.Fd())
	name := recipe + ".json"
	var st unix.Stat_t
	if err = unix.Fstatat(d, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && (st.Mode&unix.S_IFMT != unix.S_IFREG || recipe == identities && st.Nlink != 1) {
		return fmt.Errorf("existing receipt %s is not a regular file", name)
	} else if err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	tmp := "." + name + ".new"
	if err = unix.Unlinkat(d, tmp, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	fd, err := unix.Openat(d, tmp, unix.O_CREAT|unix.O_WRONLY|unix.O_EXCL|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	out := os.NewFile(uintptr(fd), tmp)
	defer unix.Unlinkat(d, tmp, 0)
	_, err = out.Write(data)
	if err == nil {
		err = out.Chmod(0644)
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return unix.Renameat(d, tmp, d, name)
}
