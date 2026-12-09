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
	"howett.net/plist"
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
	read := func(name string, args ...string) (engine.Dict, error) {
		b, e := run(ctx, name, args...)
		if e != nil {
			return nil, e
		}
		var v map[string]any
		_, e = plist.Unmarshal(b, &v)
		return engine.Dict(v), e
	}
	const hdi = "/usr/bin/hdiutil"
	attached, err := read(hdi, "attach", "-nomount", "-plist", "-imagekey", "diskimage-class=CRawDiskImage", image)
	if err != nil {
		return "", err
	}
	entries := attached.List("system-entities")
	if len(entries) == 0 {
		return "", errors.New("attachment has no devices")
	}
	whole := engine.AsDict(entries[0]).Str("dev-entry")
	devices, err := read(hdi, "info", "-plist")
	if err != nil {
		return "", err
	}
	ours := engine.ImageDevices(devices, image)
	if !strings.HasPrefix(whole, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(whole, "/dev/")) {
		return "", fmt.Errorf("cannot establish that %s belongs to %s", whole, image)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, e := run(cleanup, hdi, "detach", whole)
		err = errors.Join(err, e)
	}()
	var vol string
	for _, v := range entries {
		e := engine.AsDict(v)
		if strings.HasPrefix(e.Str("content-hint"), "41504653") {
			if vol != "" {
				return "", errors.New("multiple APFS volumes in cryptex")
			}
			vol = e.Str("dev-entry")
		}
	}
	if !strings.HasPrefix(vol, "/dev/") || !slices.Contains(ours, strings.TrimPrefix(vol, "/dev/")) {
		return "", errors.New("no verified APFS cryptex volume")
	}
	b, err := run(ctx, "/System/Library/Filesystems/apfs.fs/Contents/Resources/apfs_prepare_cryptex", vol)
	if err != nil {
		return "", err
	}
	v, err := read("/usr/sbin/diskutil", "info", "-plist", vol)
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
