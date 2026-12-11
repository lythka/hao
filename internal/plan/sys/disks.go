package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/disk/probe"
)

func plistOf(ctx context.Context, h Host, argv ...string) (Dict, error) {
	out, err := h.Run(ctx, argv...)
	if err != nil {
		return nil, err
	}
	v, err := DecodePlist(out)
	if err != nil {
		return nil, fmt.Errorf("%s: output is not a plist", strings.Join(argv, " "))
	}
	return AsDict(v), nil
}

// Policy is which side of the machine a command writes to.
type Policy = diskio.Policy

const (
	External = diskio.External
	Internal = diskio.Internal
)

// Drive is one whole disk as the questions show it.
type Drive = diskio.Drive

// Identity is what says a drive is the one the user confirmed and not another that took its number.
type Identity = diskio.Identity

func Normalize(disk string) string                                     { return probe.Normalize(disk) }
func OnDisk(device string, names ...string) bool                       { return probe.OnDisk(device, names...) }
func Containers(ctx context.Context, h Host, disk string) ([]string, error) {
	return probe.Containers(ctx, h, disk)
}
func Refusal(ctx context.Context, h Host, disk string, policy Policy, minimum int64, sources ...string) string {
	return probe.Refusal(ctx, h, disk, policy, minimum, sources...)
}
func Drives(ctx context.Context, h Host, policy Policy, minimum int64, sources ...string) ([]Drive, error) {
	return probe.Drives(ctx, h, policy, minimum, sources...)
}
func IdentityOf(ctx context.Context, h Host, disk string) (Identity, error) {
	return probe.IdentityOf(ctx, h, disk)
}
func Recheck(ctx context.Context, h Host, disk string, expected Identity, policy Policy, minimum int64, sources ...string) string {
	return probe.Recheck(ctx, h, disk, expected, policy, minimum, sources...)
}
func IdentityRefusal(ctx context.Context, h Host, disk string, expected Identity) string {
	return probe.IdentityRefusal(ctx, h, disk, expected)
}
func ImageDevices(info Dict, image string) []string { return probe.ImageDevices(info, image) }
