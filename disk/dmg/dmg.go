// Package dmg owns macOS disk image attach, detach, ownership, and APFS cryptex sealing
// operations for the disk engine (Standard A3).
package dmg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/diskio"
	"github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/disk/probe"
)

const (
	hdiutil     = "/usr/bin/hdiutil"
	diskutil    = "/usr/sbin/diskutil"
	apfsTools   = "/System/Library/Filesystems/apfs.fs/Contents/Resources"
	prepareTool = apfsTools + "/apfs_prepare_cryptex"
	attachLimit = time.Minute
	detachLimit = 10 * time.Minute
	sealDetach  = 30 * time.Second
)

// Engine implements diskio.DMG using macOS hdiutil, diskutil, and apfs_prepare_cryptex.
type Engine struct {
	Run diskio.CommandFunc // nil uses direct exec.CommandContext
}

func (e Engine) run() diskio.CommandFunc {
	if e.Run != nil {
		return e.Run
	}
	return defaultRun
}

func defaultRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...)
	b, err := c.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("%s: %w: %s", name, err, ee.Stderr)
	}
	return b, err
}

func plistCommand(ctx context.Context, run diskio.CommandFunc, name string, args ...string) (plist.Dict, error) {
	out, err := run(ctx, name, args...)
	if err != nil {
		return nil, err
	}
	v, err := plist.Decode(out)
	if err != nil {
		return nil, fmt.Errorf("%s %s: output is not a plist: %w", filepath.Base(name), strings.Join(args, " "), err)
	}
	return plist.AsDict(v), nil
}

// Attach mounts image at the new directory mountDir with owners enabled, returning a verified detach closure.
func (e Engine) Attach(ctx context.Context, image, mountDir string, writable bool) (func() error, error) {
	args := []string{"attach"}
	if !writable {
		args = append(args, "-readonly")
	}
	return e.attachWith(ctx, image, mountDir, append(args, "-nobrowse", "-owners", "on")...)
}

// AttachReadOnly mounts image read-only at the new directory mountDir with optional extra hdiutil flags.
func (e Engine) AttachReadOnly(ctx context.Context, image, mountDir string, extraArgs ...string) (func() error, error) {
	args := append([]string{"attach", "-readonly", "-nobrowse"}, extraArgs...)
	return e.attachWith(ctx, image, mountDir, args...)
}

func (e Engine) attachWith(ctx context.Context, image, mountDir string, args ...string) (func() error, error) {
	run := e.run()
	if err := os.Mkdir(mountDir, 0o755); err != nil {
		return nil, err
	}
	end := func(what string) error {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachLimit)
		defer cancel()
		_, err := run(dctx, hdiutil, "detach", what)
		return err
	}
	attached, err := plistCommand(ctx, run, hdiutil, append(args, "-mountpoint", mountDir, "-plist", image)...)
	if err != nil {
		return nil, errors.Join(err, os.Remove(mountDir))
	}
	device := ""
	if entries := attached.List("system-entities"); len(entries) > 0 {
		device = plist.AsDict(entries[0]).Str("dev-entry")
	}
	listed, err := plistCommand(ctx, run, hdiutil, "info", "-plist")
	if err == nil && !strings.HasPrefix(device, "/dev/") || err == nil && !mountedHere(listed, device, mountDir) &&
		!slices.Contains(probe.ImageDevices(listed, image), strings.TrimPrefix(device, "/dev/")) {
		err = fmt.Errorf("cannot establish that %s belongs to %s", device, image)
	}
	if err != nil {
		if de := end(mountDir); de != nil {
			return nil, errors.Join(err, de)
		}
		return nil, errors.Join(err, os.Remove(mountDir))
	}
	return func() error { return end(device) }, nil
}

// EnableOwnership enables POSIX ownership on device or mount point via diskutil.
func (e Engine) EnableOwnership(ctx context.Context, device string) error {
	_, err := e.run()(ctx, diskutil, "enableOwnership", device)
	return err
}

// CreateCryptex creates a fresh sparse raw APFS cryptex image at image sized to size bytes,
// matching the volume name and root uid/gid of the reference mounted volume at like.
func (e Engine) CreateCryptex(ctx context.Context, image string, size int64, like string) (err error) {
	const mib = 1 << 20
	if size <= 0 || size > (1<<63-1)-(mib-1) {
		return errors.New("invalid cryptex size")
	}
	st, err := os.Stat(like)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.New("reference cryptex is not a folder")
	}
	meta := st.Sys().(*syscall.Stat_t)
	run := e.run()
	info, err := plistCommand(ctx, run, diskutil, "info", "-plist", like)
	if err != nil {
		return err
	}
	volume := info.Str("VolumeName")
	if volume == "" {
		return errors.New("reference cryptex has no volume name")
	}
	f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	err = f.Truncate((size + mib - 1) / mib * mib)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	err = e.withRaw(ctx, image, func(whole string, _ []any, _ []string) error {
		_, err := run(ctx, apfsTools+"/newfs_apfs", "-i", "-U", fmt.Sprint(meta.Uid), "-G", fmt.Sprint(meta.Gid), "-v", volume, whole)
		return err
	})
	if err != nil {
		err = errors.Join(err, os.Remove(image))
	}
	return err
}

func (e Engine) withRaw(ctx context.Context, image string, body func(whole string, entries []any, ours []string) error) (err error) {
	image, err = filepath.Abs(image)
	if err != nil {
		return err
	}
	run := e.run()
	attached, err := plistCommand(ctx, run, hdiutil, "attach", "-nomount", "-plist", "-imagekey", "diskimage-class=CRawDiskImage", image)
	if err != nil {
		return err
	}
	entries := attached.List("system-entities")
	if len(entries) == 0 {
		return errors.New("attachment has no devices")
	}
	whole := plist.AsDict(entries[0]).Str("dev-entry")
	devices, err := plistCommand(ctx, run, hdiutil, "info", "-plist")
	if err != nil {
		if strings.HasPrefix(whole, "/dev/") {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), sealDetach)
			defer cancel()
			_, de := run(cleanup, hdiutil, "detach", whole)
			err = errors.Join(err, de)
		}
		return err
	}
	ours := probe.ImageDevices(devices, image)
	if !strings.HasPrefix(whole, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(whole, "/dev/")) {
		return fmt.Errorf("cannot establish that %s belongs to %s", whole, image)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), sealDetach)
		defer cancel()
		_, de := run(cleanup, hdiutil, "detach", whole)
		err = errors.Join(err, de)
	}()
	return body(whole, entries, ours)
}

// SealCryptex attaches a raw APFS cryptex image, runs apfs_prepare_cryptex, verifies the
// volume reports Sealed, and detaches the image.
func (e Engine) SealCryptex(ctx context.Context, image string) (line string, err error) {
	image, err = filepath.Abs(image)
	if err != nil {
		return "", err
	}
	if st, e := os.Lstat(image); e != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular cryptex image at %s", image)
	}
	run := e.run()
	err = e.withRaw(ctx, image, func(_ string, entries []any, ours []string) error {
		var volDev string
		for _, v := range entries {
			ent := plist.AsDict(v)
			if strings.HasPrefix(ent.Str("content-hint"), "41504653") {
				if volDev != "" {
					return errors.New("multiple APFS volumes in cryptex")
				}
				volDev = ent.Str("dev-entry")
			}
		}
		if !strings.HasPrefix(volDev, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(volDev, "/dev/")) {
			return errors.New("no verified APFS cryptex volume")
		}
		b, err := run(ctx, prepareTool, volDev)
		if err != nil {
			return err
		}
		v, err := plistCommand(ctx, run, diskutil, "info", "-plist", volDev)
		if err != nil {
			return err
		}
		if v["Sealed"] != true && v["Sealed"] != "Yes" {
			return fmt.Errorf("%s did not seal", image)
		}
		output := strings.TrimSpace(string(b))
		for l := range strings.SplitSeq(output, "\n") {
			if strings.Contains(strings.ToLower(l), "root hash") {
				line = l
				return nil
			}
		}
		line = output[max(0, len(output)-200):]
		return nil
	})
	return line, err
}

// Mounted attaches image read-only at a private directory inside workDir, passes its opened
// root to fn, and reliably detaches (with retry and rep.Undo cleanup) however fn ends.
func Mounted(ctx context.Context, rep *work.Report, workDir, image string, fn func(*os.Root) error, options ...string) error {
	dir, err := os.MkdirTemp(workDir, "mnt-")
	if err != nil {
		return &work.Stop{What: "a macOS 27 image could not be opened", Left: "nothing was made", Err: err}
	}
	var (
		mu   sync.Mutex
		gone bool
		dev  = dir
	)
	detach := func(dctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if gone {
			return nil
		}
		dctx, cancel := context.WithTimeout(dctx, sealDetach)
		defer cancel()
		var derr error
		for try := range 4 {
			args := []string{"detach", dev}
			if try == 3 {
				args = append(args, "-force")
			}
			cmd := exec.CommandContext(dctx, hdiutil, args...)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
			cmd.WaitDelay = 5 * time.Second
			var out []byte
			if out, derr = cmd.CombinedOutput(); derr == nil {
				gone = true
				return os.Remove(dir)
			}
			derr = fmt.Errorf("hdiutil detach %s: %w: %s", dev, derr, out)
			if dev == dir {
				gone = true
				return os.Remove(dir)
			}
			select {
			case <-dctx.Done():
				return derr
			case <-time.After(time.Second):
			}
		}
		return derr
	}

	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attachLimit)
	defer cancel()
	args := append([]string{"attach", "-readonly", "-nobrowse", "-noverify", "-noautoopen", "-mountpoint", dir, "-plist"}, options...)
	cmd := exec.CommandContext(actx, hdiutil, append(args, image)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, aerr := cmd.Output()
	if aerr == nil {
		v, perr := plist.Decode(out)
		if perr != nil {
			aerr = perr
		} else {
			volume := false
			for _, ent := range plist.AsDict(v).List("system-entities") {
				d := plist.AsDict(ent)
				if dev == dir && d.Str("dev-entry") != "" {
					dev = d.Str("dev-entry")
				}
				volume = volume || d.Str("mount-point") != ""
			}
			if !volume {
				aerr = errors.New("it holds no volume that can be read")
			}
		}
	}
	if aerr != nil {
		_ = detach(context.Background())
		return &work.Stop{What: "a macOS 27 image could not be opened", Left: "nothing was made",
			Err: fmt.Errorf("hdiutil attach %s: %w: %s", image, aerr, strings.TrimSpace(stderr.String()))}
	}
	if rep != nil {
		rep.Undo("detach "+image, detach)
	}
	err = context.Cause(ctx)
	if err == nil {
		var root *os.Root
		if root, err = os.OpenRoot(dir); err == nil {
			err = fn(root)
			root.Close()
		} else {
			err = &work.Stop{What: "a macOS 27 image could not be read", Left: "nothing was made", Err: err}
		}
	}
	return errors.Join(err, detach(context.WithoutCancel(ctx)))
}

// MountedChecked clones (or copies) image into a private temp directory under workDir, verifies
// its SHA-256 against wantSHA (when non-empty), and mounts it read-only via Mounted.
func MountedChecked(ctx context.Context, rep *work.Report, workDir, image, wantSHA string, fn func(*os.Root) error, options ...string) error {
	st, err := os.Stat(image)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", image)
	}
	dir, err := os.MkdirTemp(workDir, "dmg-checked-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	copyPath := filepath.Join(dir, filepath.Base(image))
	var add func(int64)
	if rep != nil {
		rep.Phase("checking", st.Size())
		add = rep.Add
	}
	var got string
	if unix.Clonefile(image, copyPath, unix.CLONE_NOOWNERCOPY) == nil {
		got, err = work.HashFile(ctx, nil, copyPath, add)
	} else {
		var in *os.File
		if in, err = os.Open(image); err == nil {
			got, _, err = work.NewFile(ctx, nil, copyPath, 0o600, in, add)
			in.Close()
		}
	}
	if err != nil {
		return err
	}
	if wantSHA != "" && got != wantSHA {
		return fmt.Errorf("%s: sha256 %s, want %s", image, got, wantSHA)
	}
	return Mounted(ctx, rep, dir, copyPath, fn, options...)
}

func mountedHere(listed plist.Dict, device, dir string) bool {
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for _, i := range listed.List("images") {
		has, here := false, false
		for _, e := range plist.AsDict(i).List("system-entities") {
			entity := plist.AsDict(e)
			has = has || entity.Str("dev-entry") == device
			if at := entity.Str("mount-point"); at != "" {
				if real, err := filepath.EvalSymlinks(at); err == nil && real == want {
					here = true
				}
			}
		}
		if has && here {
			return true
		}
	}
	return false
}
