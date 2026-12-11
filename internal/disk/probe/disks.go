// Package probe inspects macOS disks, APFS containers, and attached disk images
// through a Host command runner and decides whether a target disk may safely be erased.
package probe

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/plist"
)

var wholeDisk = regexp.MustCompile(`^disk[0-9]+$`)

// Normalize turns /dev/disk4 and /dev/rdisk4 into disk4.
func Normalize(disk string) string {
	if s, ok := strings.CutPrefix(disk, "/dev/r"); ok {
		return s
	}
	return strings.TrimPrefix(disk, "/dev/")
}

// OnDisk reports whether device is one of names or a slice of one.
func OnDisk(device string, names ...string) bool {
	device = strings.TrimPrefix(device, "/dev/")
	for _, n := range names {
		if device == n || strings.HasPrefix(device, n+"s") {
			return true
		}
	}
	return false
}

func plistOf(ctx context.Context, h diskio.Host, argv ...string) (plist.Dict, error) {
	out, err := h.Run(ctx, argv...)
	if err != nil {
		return nil, err
	}
	v, err := plist.Decode(out)
	if err != nil {
		return nil, fmt.Errorf("%s: output is not a plist", strings.Join(argv, " "))
	}
	return plist.AsDict(v), nil
}

func describe(ctx context.Context, h diskio.Host, name string) (plist.Dict, []string, error) {
	info, err := plistOf(ctx, h, "diskutil", "info", "-plist", name)
	if err != nil {
		return nil, nil, err
	}
	containers, err := containersOn(ctx, h, name)
	if err != nil {
		return nil, nil, err
	}
	return info, containers, nil
}

func containersOn(ctx context.Context, h diskio.Host, name string) ([]string, error) {
	apfs, err := plistOf(ctx, h, "diskutil", "apfs", "list", "-plist")
	if err == nil && apfs["Containers"] == nil {
		err = errors.New("diskutil apfs list names no containers")
	}
	if err != nil {
		return nil, err
	}
	var containers []string
	for _, c := range apfs.List("Containers") {
		row := plist.AsDict(c)
		for _, s := range row.List("PhysicalStores") {
			if strings.HasPrefix(plist.AsDict(s).Str("DeviceIdentifier"), name+"s") {
				containers = append(containers, row.Str("ContainerReference"))
				break
			}
		}
	}
	return containers, nil
}

// Containers returns the APFS containers whose physical stores are partitions of disk.
func Containers(ctx context.Context, h diskio.Host, disk string) ([]string, error) {
	return containersOn(ctx, h, Normalize(disk))
}

// Refusal returns the first reason disk may not be erased under policy, or "" when it may.
func Refusal(ctx context.Context, h diskio.Host, disk string, policy diskio.Policy, minimum int64, sources ...string) string {
	name := Normalize(disk)
	if !wholeDisk.MatchString(name) {
		return "not a whole disk name (diskN)"
	}
	info, containers, err := describe(ctx, h, name)
	if err != nil {
		return "the disk could not be read; reconnect it and try again"
	}
	if !info.Bool("WholeDisk") {
		return "not a whole disk"
	}
	if info.Str("VirtualOrPhysical") == "Virtual" {
		return "virtual (disk image / RAM disk)"
	}
	internal := info.Bool("Internal")
	removable := info.Bool("Removable") || info.Bool("RemovableMedia") || info.Bool("Ejectable")
	switch policy {
	case diskio.Internal:
		if !internal {
			return "not internal"
		}
		if removable {
			return "removable"
		}
		if info.Str("BusProtocol") == "USB" {
			return "USB"
		}
	default:
		if internal && !removable {
			return "internal: this command writes only to an external disk"
		}
	}
	names := append([]string{name}, containers...)
	root, err := plistOf(ctx, h, "diskutil", "info", "-plist", "/")
	if err != nil || root.Str("DeviceIdentifier") == "" {
		return "macOS did not say which disk it runs from; try again"
	}
	if OnDisk(root.Str("DeviceIdentifier"), names...) {
		return "holds the running system"
	}
	size := sizeOf(info)
	if size < minimum {
		return fmt.Sprintf("too small: %.1f GB available; %.1f GB required", float64(size)/1e9, float64(minimum)/1e9)
	}
	if len(sources) > 0 {
		out, err := h.Run(ctx, append([]string{"df", "-P"}, sources...)...)
		if err != nil {
			return "macOS did not say which drive hao's files are on; try again"
		}
		lines := strings.Split(string(out), "\n")
		for _, line := range lines[min(1, len(lines)):] {
			if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "/dev/") && OnDisk(f[0], names...) {
				return "this is the drive the installer is running from"
			}
		}
	}
	return ""
}

func sizeOf(info plist.Dict) int64 {
	if n := info.Int("TotalSize"); n > 0 {
		return n
	}
	return info.Int("Size")
}

// Drives lists the whole disks policy could write to, each with any refusal reason.
func Drives(ctx context.Context, h diskio.Host, policy diskio.Policy, minimum int64, sources ...string) ([]diskio.Drive, error) {
	scope := "external"
	if policy == diskio.Internal {
		scope = "internal"
	}
	list, err := plistOf(ctx, h, "diskutil", "list", "-plist", scope, "physical")
	if err != nil {
		return nil, err
	}
	var out []diskio.Drive
	for _, v := range list.List("WholeDisks") {
		id, _ := v.(string)
		info, err := plistOf(ctx, h, "diskutil", "info", "-plist", id)
		if err != nil {
			out = append(out, diskio.Drive{ID: id, Media: "disk", Refusal: "the disk could not be read; reconnect it and try again"})
			continue
		}
		media := strings.TrimSpace(info.Str("MediaName"))
		if media == "" {
			media = strings.TrimSpace(info.Str("IORegistryEntryName"))
		}
		if media == "" {
			media = "disk"
		}
		why := Refusal(ctx, h, id, policy, minimum, sources...)
		fixed := !(info.Bool("Removable") || info.Bool("RemovableMedia") || info.Bool("Ejectable"))
		own := policy == diskio.External && (info.Bool("Internal") && fixed || why == "holds the running system")
		out = append(out, diskio.Drive{ID: id, Media: media, Bytes: sizeOf(info), Refusal: why, Own: own})
	}
	return out, nil
}

// IdentityOf reads disk's hardware and partition identity.
func IdentityOf(ctx context.Context, h diskio.Host, disk string) (diskio.Identity, error) {
	name := Normalize(disk)
	info, _, err := describe(ctx, h, name)
	if err != nil {
		return diskio.Identity{}, err
	}
	path := info.Str("DeviceTreePath")
	if path == "" {
		path = info.Str("IORegistryEntryName")
	}
	if path == "" {
		return diskio.Identity{}, fmt.Errorf("/dev/%s: diskutil names no device path for it: hao cannot tell it from another disk", name)
	}
	id := diskio.Identity{Media: strings.TrimSpace(info.Str("MediaName")), Bus: info.Str("BusProtocol"), Path: path, Size: sizeOf(info)}
	if u := info.Str("VolumeUUID"); u != "" {
		id.Partitions = append(id.Partitions, u)
	}
	list, err := plistOf(ctx, h, "diskutil", "list", "-plist", name)
	if err != nil {
		return diskio.Identity{}, err
	}
	if all := list.List("AllDisksAndPartitions"); len(all) > 0 {
		for _, p := range plist.AsDict(all[0]).List("Partitions") {
			pd := plist.AsDict(p)
			u := pd.Str("DiskUUID")
			if u == "" {
				u = pd.Str("VolumeUUID")
			}
			if u == "" {
				u = strings.TrimPrefix(pd.Str("DeviceIdentifier"), name)
			}
			id.Partitions = append(id.Partitions, u)
		}
	}
	slices.Sort(id.Partitions)
	return id, nil
}

// Recheck returns why disk may not be erased now despite prior confirmation, or "".
func Recheck(ctx context.Context, h diskio.Host, disk string, expected diskio.Identity, policy diskio.Policy, minimum int64, sources ...string) string {
	if why := Refusal(ctx, h, disk, policy, minimum, sources...); why != "" {
		return why
	}
	return IdentityRefusal(ctx, h, disk, expected)
}

// IdentityRefusal returns why the disk at disk's number no longer matches expected, or "".
func IdentityRefusal(ctx context.Context, h diskio.Host, disk string, expected diskio.Identity) string {
	now, err := IdentityOf(ctx, h, disk)
	if err != nil {
		return "the disk could not be read; reconnect it and try again"
	}
	var changed []string
	if now.Media != expected.Media {
		changed = append(changed, "media")
	}
	if now.Size != expected.Size {
		changed = append(changed, "size")
	}
	if now.Bus != expected.Bus {
		changed = append(changed, "bus")
	}
	if now.Path != expected.Path {
		changed = append(changed, "path")
	}
	if !slices.Equal(now.Partitions, expected.Partitions) {
		changed = append(changed, "partitions")
	}
	if len(changed) > 0 {
		return "it is not the disk that was confirmed (" + strings.Join(changed, ", ") + " changed): was it unplugged or swapped?"
	}
	return ""
}

var imageDevice = regexp.MustCompile(`^/dev/disk[0-9]{1,4}(s[0-9]{1,4})*$`)

// ImageDevices returns the device names (without /dev/) that `hdiutil info -plist` lists for image.
func ImageDevices(info plist.Dict, image string) []string {
	var devs []string
	want := resolvedPath(image)
	for _, i := range info.List("images") {
		row := plist.AsDict(i)
		if resolvedPath(row.Str("image-path")) != want {
			continue
		}
		for _, e := range row.List("system-entities") {
			if dev := plist.AsDict(e).Str("dev-entry"); imageDevice.MatchString(dev) {
				devs = append(devs, strings.TrimPrefix(dev, "/dev/"))
			}
		}
	}
	return devs
}

func resolvedPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
