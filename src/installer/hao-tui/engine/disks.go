package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Policy is which side of the machine a command writes to (tools/hao/src/disks.py).
type Policy string

const (
	External Policy = "external" // create-installer and build-disk: an external physical whole disk
	Internal Policy = "internal" // install: this Mac's own disk, from the installer's Recovery
)

// Drive is one whole disk as the questions show it.
type Drive struct {
	ID      string // disk4
	Media   string // SanDisk Ultra
	Bytes   int64
	Refusal string // why it may not be erased; empty when it may
	Own     bool   // one of this Mac's own disks (internal and fixed, or holding the running system)
}

// Label is "disk4  SanDisk Ultra 62.0 GB", the confirmation line's name for the drive.
func (d Drive) Label() string {
	return fmt.Sprintf("%s  %s %.1f GB", d.ID, d.Media, float64(d.Bytes)/1e9)
}

var wholeDisk = regexp.MustCompile(`^disk[0-9]+$`)

// Normalize turns /dev/disk4 and /dev/rdisk4 into disk4.
func Normalize(disk string) string {
	if s, ok := strings.CutPrefix(disk, "/dev/r"); ok {
		return s
	}
	return strings.TrimPrefix(disk, "/dev/")
}

// on reports whether DEVICE is one of NAMES or a slice of one (ssdinstall's rule).
func on(device string, names []string) bool {
	device = strings.TrimPrefix(device, "/dev/")
	for _, n := range names {
		if device == n || strings.HasPrefix(device, n+"s") {
			return true
		}
	}
	return false
}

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

// describe returns diskutil's info for NAME and the APFS containers whose physical stores are on it.
func describe(ctx context.Context, h Host, name string) (Dict, []string, error) {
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

// containersOn are the APFS containers whose physical stores are partitions of NAME.
func containersOn(ctx context.Context, h Host, name string) ([]string, error) {
	// Without this list a disk whose container runs this Mac looks like any other: no list, no answer.
	apfs, err := plistOf(ctx, h, "diskutil", "apfs", "list", "-plist")
	if err == nil && apfs["Containers"] == nil {
		err = errors.New("diskutil apfs list names no containers")
	}
	if err != nil {
		return nil, err
	}
	var containers []string
	for _, c := range apfs.List("Containers") {
		row := AsDict(c)
		for _, s := range row.List("PhysicalStores") {
			if strings.HasPrefix(AsDict(s).Str("DeviceIdentifier"), name+"s") {
				containers = append(containers, row.Str("ContainerReference"))
				break
			}
		}
	}
	return containers, nil
}

// Refusal is the first reason DISK may not be erased under POLICY, or "" when it may. sources are folders whose
// drive must not be erased (the installer's own kit when it runs from a drive). A question macOS does not answer is a
// reason too.
func Refusal(ctx context.Context, h Host, disk string, policy Policy, minimum int64, sources ...string) string {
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
	case Internal:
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
	if on(root.Str("DeviceIdentifier"), names) {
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
			if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "/dev/") && on(f[0], names) {
				return "this is the drive the installer is running from"
			}
		}
	}
	return ""
}

func sizeOf(info Dict) int64 {
	if n := info.Int("TotalSize"); n > 0 {
		return n
	}
	return info.Int("Size")
}

// Drives lists the whole disks POLICY could write to, each with the reason it may not be erased, in diskutil's order.
func Drives(ctx context.Context, h Host, policy Policy, minimum int64, sources ...string) ([]Drive, error) {
	scope := "external"
	if policy == Internal {
		scope = "internal"
	}
	list, err := plistOf(ctx, h, "diskutil", "list", "-plist", scope, "physical")
	if err != nil {
		return nil, err
	}
	var out []Drive
	for _, v := range list.List("WholeDisks") {
		id, _ := v.(string)
		info, err := plistOf(ctx, h, "diskutil", "info", "-plist", id)
		if err != nil {
			out = append(out, Drive{ID: id, Media: "disk", Refusal: "the disk could not be read; reconnect it and try again"})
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
		own := policy == External && (info.Bool("Internal") && fixed || why == "holds the running system")
		out = append(out, Drive{ID: id, Media: media, Bytes: sizeOf(info), Refusal: why, Own: own})
	}
	return out, nil
}

// Identity is what says a drive is the one the user confirmed and not another that took its number.
type Identity struct {
	Media, Bus, Path string
	Size             int64
	Partitions       []string
}

// IdentityOf reads DISK's identity (disks.py identity).
func IdentityOf(ctx context.Context, h Host, disk string) (Identity, error) {
	name := Normalize(disk)
	info, _, err := describe(ctx, h, name)
	if err != nil {
		return Identity{}, err
	}
	path := info.Str("DeviceTreePath")
	if path == "" {
		path = info.Str("IORegistryEntryName")
	}
	if path == "" {
		return Identity{}, fmt.Errorf("/dev/%s: diskutil names no device path for it: hao cannot tell it from another disk", name)
	}
	id := Identity{Media: strings.TrimSpace(info.Str("MediaName")), Bus: info.Str("BusProtocol"), Path: path, Size: sizeOf(info)}
	if u := info.Str("VolumeUUID"); u != "" { // one volume on the whole disk: the list below names no partition
		id.Partitions = append(id.Partitions, u)
	}
	list, err := plistOf(ctx, h, "diskutil", "list", "-plist", name)
	if err != nil {
		return Identity{}, err
	}
	if all := list.List("AllDisksAndPartitions"); len(all) > 0 {
		for _, p := range AsDict(all[0]).List("Partitions") {
			pd := AsDict(p)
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

// Recheck is why DISK may not be erased now although it was confirmed with identity EXPECTED, or "".
func Recheck(ctx context.Context, h Host, disk string, expected Identity, policy Policy, minimum int64, sources ...string) string {
	if why := Refusal(ctx, h, disk, policy, minimum, sources...); why != "" {
		return why
	}
	return IdentityRefusal(ctx, h, disk, expected)
}

// IdentityRefusal is why the disk at DISK's number is not the one with identity EXPECTED, or "". Recheck ends with it; a
// caller that has to ask again later, right before it erases, asks only this.
func IdentityRefusal(ctx context.Context, h Host, disk string, expected Identity) string {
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

// OnDisk reports whether DEVICE is one of NAMES or a slice of one.
func OnDisk(device string, names ...string) bool { return on(device, names) }

// Containers are the APFS containers whose physical stores are partitions of DISK: what has to be unmounted with it.
func Containers(ctx context.Context, h Host, disk string) ([]string, error) {
	return containersOn(ctx, h, Normalize(disk))
}

var imageDevice = regexp.MustCompile(`^/dev/disk[0-9]{1,4}(s[0-9]{1,4})*$`)

// ImageDevices are the devices `hdiutil info -plist` (INFO) lists for the image file IMAGE, without /dev/; none when it is
// not attached. This and not what attach said decides which devices hao touches: a number can have gone to another image
// since.
func ImageDevices(info Dict, image string) []string {
	var devs []string
	for _, i := range info.List("images") {
		row := AsDict(i)
		if resolvedPath(row.Str("image-path")) != resolvedPath(image) {
			continue
		}
		for _, e := range row.List("system-entities") {
			if dev := AsDict(e).Str("dev-entry"); imageDevice.MatchString(dev) {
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
