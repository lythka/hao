// Package dmg owns macOS disk image attach, detach, ownership, and APFS cryptex sealing
// operations for the disk engine (Standard A3).
package dmg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/plist"
	"github.com/lythka/hao/internal/disk/probe"
)

const (
	hdiutil     = "/usr/bin/hdiutil"
	diskutil    = "/usr/sbin/diskutil"
	prepareTool = "/System/Library/Filesystems/apfs.fs/Contents/Resources/apfs_prepare_cryptex"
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
	attached, err := plistCommand(ctx, run, hdiutil, "attach", "-nomount", "-plist", "-imagekey", "diskimage-class=CRawDiskImage", image)
	if err != nil {
		return "", err
	}
	entries := attached.List("system-entities")
	if len(entries) == 0 {
		return "", errors.New("attachment has no devices")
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
		return "", err
	}
	ours := probe.ImageDevices(devices, image)
	if !strings.HasPrefix(whole, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(whole, "/dev/")) {
		return "", fmt.Errorf("cannot establish that %s belongs to %s", whole, image)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), sealDetach)
		defer cancel()
		_, de := run(cleanup, hdiutil, "detach", whole)
		err = errors.Join(err, de)
	}()

	var volDev string
	for _, v := range entries {
		ent := plist.AsDict(v)
		if strings.HasPrefix(ent.Str("content-hint"), "41504653") {
			if volDev != "" {
				return "", errors.New("multiple APFS volumes in cryptex")
			}
			volDev = ent.Str("dev-entry")
		}
	}
	if !strings.HasPrefix(volDev, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(volDev, "/dev/")) {
		return "", errors.New("no verified APFS cryptex volume")
	}
	b, err := run(ctx, prepareTool, volDev)
	if err != nil {
		return "", err
	}
	v, err := plistCommand(ctx, run, diskutil, "info", "-plist", volDev)
	if err != nil {
		return "", err
	}
	if v["Sealed"] != true && v["Sealed"] != "Yes" {
		return "", fmt.Errorf("%s did not seal", image)
	}
	output := strings.TrimSpace(string(b))
	for l := range strings.SplitSeq(output, "\n") {
		if strings.Contains(strings.ToLower(l), "root hash") {
			return l, nil
		}
	}
	return output[max(0, len(output)-200):], nil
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
