// Package cryptex seals assembled images and checks cache-family receipts.
package cryptex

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

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

type command func(context.Context, string, ...string) ([]byte, error)

func apple(ctx context.Context, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...)
	b, err := c.Output()
	if e, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("%s: %w: %s", name, err, e.Stderr)
	}
	return b, err
}

// Seal asks APFS to seal a regular raw image and confirms the returned volume is sealed.
func Seal(ctx context.Context, image string) (string, error) { return seal(ctx, image, apple) }
func seal(ctx context.Context, image string, run command) (line string, err error) {
	image, err = filepath.Abs(image)
	if err != nil {
		return "", err
	}
	if st, e := os.Lstat(image); e != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular cryptex image at %s", image)
	}
	return sealRaw(ctx, image, run)
}

func withRaw(ctx context.Context, image string, run command, body func(string, []any, []string) error) (err error) {
	image, err = filepath.Abs(image)
	if err != nil {
		return err
	}
	const hdi = "/usr/bin/hdiutil"
	attached, err := plistCommand(ctx, run, hdi, "attach", "-nomount", "-plist", "-imagekey", "diskimage-class=CRawDiskImage", image)
	if err != nil {
		return err
	}
	entries := attached.List("system-entities")
	if len(entries) == 0 {
		return errors.New("attachment has no devices")
	}
	whole := engine.AsDict(entries[0]).Str("dev-entry")
	devices, err := plistCommand(ctx, run, hdi, "info", "-plist")
	if err != nil {
		// macOS did not say which devices are this image's. The one it just named for this attachment is let go
		// again, so that the image is not left attached; a device that macOS lists for another image is not.
		if strings.HasPrefix(whole, "/dev/") {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			_, e := run(cleanup, hdi, "detach", whole)
			err = errors.Join(err, e)
		}
		return err
	}
	ours := engine.ImageDevices(devices, image)
	if !strings.HasPrefix(whole, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(whole, "/dev/")) {
		return fmt.Errorf("cannot establish that %s belongs to %s", whole, image)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, e := run(cleanup, hdi, "detach", whole)
		err = errors.Join(err, e)
	}()
	return body(whole, entries, ours)
}

func sealRaw(ctx context.Context, image string, run command) (string, error) {
	var line string
	err := withRaw(ctx, image, run, func(_ string, entries []any, ours []string) error {
		var vol string
		for _, v := range entries {
			e := engine.AsDict(v)
			if strings.HasPrefix(e.Str("content-hint"), "41504653") {
				if vol != "" {
					return errors.New("multiple APFS volumes in cryptex")
				}
				vol = e.Str("dev-entry")
			}
		}
		if !strings.HasPrefix(vol, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(vol, "/dev/")) {
			return errors.New("no verified APFS cryptex volume")
		}
		b, err := run(ctx, "/System/Library/Filesystems/apfs.fs/Contents/Resources/apfs_prepare_cryptex", vol)
		if err != nil {
			return err
		}
		v, err := plistCommand(ctx, run, "/usr/sbin/diskutil", "info", "-plist", vol)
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
