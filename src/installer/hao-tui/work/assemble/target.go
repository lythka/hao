package assemble

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// tools is how a Target asks and changes macOS: through the assembler, so every command is recorded.
type tools interface {
	run(ctx context.Context, argv ...string) error
	read(ctx context.Context, argv ...string) ([]byte, error)
	plist(ctx context.Context, argv ...string) (engine.Dict, error)
}

// asHost lets the disk rules of engine ask through the same tools.
type asHost struct{ t tools }

func (h asHost) Run(ctx context.Context, argv ...string) ([]byte, error) {
	return h.t.read(ctx, argv...)
}

// Target is what the layers are written to: everything that differs between a raw image file and a whole disk. The
// assembler never names a device or a mount point itself.
type Target interface {
	// Kind is "image" or "disk".
	Kind() string
	// prepare makes the target ready to be partitioned: a new image attached, or a disk accepted and unmounted.
	prepare(ctx context.Context, t tools) error
	// adopt takes what a failed run left, without erasing it.
	adopt(ctx context.Context, t tools) error
	// whole is /dev/diskN once prepared.
	whole() string
	// binding is what every change to the System is checked against: the image file, or the whole disk.
	binding() string
	// attached is a device the build attached and has not released.
	attached() string
	// release gives the target back, once every volume is unmounted.
	release(ctx context.Context, t tools) error
	// record is build.json's "target"; nil for an image, whose record has none.
	record() *pyjson.Object
}

// partition makes one GPT: s1 the ESP diskutil adds, s2 the APFS container with its first volume.
func partition(ctx context.Context, t tools, target Target, name string) error {
	return t.run(ctx, "diskutil", "partitionDisk", target.whole(), "GPT", "APFS", name, "100%")
}

func espDevice(t Target) string { return t.whole() + "s1" }

func storeOf(t Target) string { return strings.TrimPrefix(t.whole(), "/dev/") + "s2" }

// targetFor is the configuration's target: exactly one of image and disk.
func targetFor(c *Config) (Target, error) {
	if (c.Image != "") == (c.Disk != "") {
		return nil, errors.New("configuration must name exactly one target: image or disk")
	}
	if c.Disk == "" {
		return &imageTarget{image: c.Image, size: c.SizeBytes}, nil
	}
	policy := engine.Policy(c.DiskPolicy)
	if c.DiskPolicy == "" {
		policy = engine.Internal
	}
	if policy != engine.Internal && policy != engine.External {
		return nil, fmt.Errorf("disk policy %q: one of internal, external", c.DiskPolicy)
	}
	return &diskTarget{name: engine.Normalize(c.Disk), minimum: c.SizeBytes, confirm: c.ConfirmDisk, sources: c.sources(),
		policy: policy, identity: c.Identity}, nil
}

// imageTarget is a new raw image file of SIZE bytes, attached without mounting.
type imageTarget struct {
	image  string
	size   int64
	dev    string
	darwin int // host Darwin major version; >= 26 releases with diskutil eject
}

var wholeDevice = regexp.MustCompile(`^/dev/disk[0-9]+$`)

func diskNumber(dev string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(dev, "/dev/disk"))
	if err != nil {
		return int(^uint(0) >> 1)
	}
	return n
}

func (i *imageTarget) Kind() string           { return "image" }
func (i *imageTarget) whole() string          { return i.dev }
func (i *imageTarget) binding() string        { return i.image }
func (i *imageTarget) attached() string       { return i.dev }
func (i *imageTarget) record() *pyjson.Object { return nil }

func (i *imageTarget) prepare(ctx context.Context, t tools) error {
	if err := os.MkdirAll(filepath.Dir(i.image), 0o755); err != nil {
		return err
	}
	// never a file or link that is there: an image somebody has is not overwritten
	f, err := os.OpenFile(i.image, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Truncate(i.size), f.Close()); err != nil {
		return err
	}
	return i.adopt(ctx, t)
}

func (i *imageTarget) adopt(ctx context.Context, t tools) error {
	if st, err := os.Lstat(i.image); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("no image to resume: %s", i.image)
	}
	said, err := t.plist(ctx, "hdiutil", "attach", "-imagekey", "diskimage-class=CRawDiskImage", "-nomount", "-plist", i.image)
	if err != nil {
		return err
	}
	// When attaching an already-partitioned GPT+APFS raw image, hdiutil's system-entities can list
	// the synthesized APFS container whole disk (/dev/disk35) before the physical GPT whole disk
	// (/dev/disk33). Prefer the GUID_partition_scheme entry, falling back to the lowest-numbered
	// whole disk only for unpartitioned (newly created) images.
	dev := ""
	fallback := ""
	for _, e := range said.List("system-entities") {
		row := engine.AsDict(e)
		d := row.Str("dev-entry")
		if !wholeDevice.MatchString(d) {
			continue
		}
		if row.Str("content-hint") == "GUID_partition_scheme" {
			dev = d
			break
		}
		if fallback == "" || diskNumber(d) < diskNumber(fallback) {
			fallback = d
		}
	}
	if dev == "" {
		dev = fallback
	}
	if dev == "" {
		return errors.New("hdiutil attached the image as no whole disk")
	}
	// What attach said is not enough to write to a disk: the list of attached images has to name this file for it.
	info, err := t.plist(ctx, "hdiutil", "info", "-plist")
	if err != nil {
		return err
	}
	if !slices.Contains(engine.ImageDevices(info, i.image), strings.TrimPrefix(dev, "/dev/")) {
		return fmt.Errorf("%s is not listed as the image file %s; nothing was written to it", dev, i.image)
	}
	i.dev = dev
	return nil
}

func (i *imageTarget) release(ctx context.Context, t tools) error {
	var err error
	if i.darwin >= 26 {
		err = t.run(ctx, "diskutil", "eject", i.dev)
	} else {
		err = t.run(ctx, "hdiutil", "detach", i.dev)
	}
	if err != nil {
		return err
	}
	i.dev = ""
	return nil
}

// diskTarget is a whole disk, erased: the Mac's own disk from the installer's Recovery (policy internal), or an external
// SSD (policy external). The container fills the disk, so MINIMUM is the least it must hold.
type diskTarget struct {
	name     string // disk0
	minimum  int64
	confirm  string
	sources  []string
	policy   engine.Policy
	identity *engine.Identity
	accepted string
}

func (d *diskTarget) Kind() string     { return "disk" }
func (d *diskTarget) whole() string    { return d.accepted }
func (d *diskTarget) binding() string  { return d.accepted }
func (d *diskTarget) attached() string { return "" }

func (d *diskTarget) release(context.Context, tools) error { return nil }

func (d *diskTarget) record() *pyjson.Object {
	return pyjson.New().Set("kind", "disk").Set("disk", "/dev/"+d.name).Set("policy", string(d.policy)).
		Set("minimum_bytes", d.minimum).Set("accepted", d.accepted != "")
}

// refusal is the first reason this disk may not be erased, or "". The rules and their order are engine.Refusal's (whole
// disk, not virtual, the policy, not the running system by its containers too, large enough, none of hao's own folders),
// then the name the person typed, then the identity the person confirmed.
func (d *diskTarget) refusal(ctx context.Context, t tools) string {
	if why := engine.Refusal(ctx, asHost{t}, d.name, d.policy, d.minimum, d.sources...); why != "" {
		return why
	}
	if d.confirm != d.name {
		return "not confirmed: confirm_disk must be " + d.name
	}
	if d.identity == nil {
		return "not confirmed: the configuration has no identity of the disk the person chose"
	}
	return engine.IdentityRefusal(ctx, asHost{t}, d.name, *d.identity)
}

func (d *diskTarget) refused(why string) error {
	return fmt.Errorf("/dev/%s: %s; refusing", d.name, why)
}

func (d *diskTarget) prepare(ctx context.Context, t tools) error {
	if why := d.refusal(ctx, t); why != "" {
		return d.refused(why)
	}
	containers, err := engine.Containers(ctx, asHost{t}, d.name)
	if err != nil {
		return d.refused("the disk could not be read; reconnect it and try again")
	}
	// The synthesized APFS disks first (unmountDisk of the store may not unmount them), then the disk. What they answer
	// is not trusted; the mount table is.
	names := append([]string{d.name}, containers...)
	for _, name := range append(slices.Clone(containers), d.name) {
		_ = t.run(ctx, "diskutil", "unmountDisk", name)
	}
	table, err := t.read(ctx, "mount")
	if err != nil {
		return d.refused("macOS did not say what is mounted; try again")
	}
	for line := range strings.SplitSeq(string(table), "\n") {
		device, rest, _ := strings.Cut(line, " on ")
		if engine.OnDisk(device, names...) {
			if i := strings.LastIndex(rest, " ("); i >= 0 {
				rest = rest[:i]
			}
			return fmt.Errorf("%s is still mounted at %s", device, rest)
		}
	}
	// Unmounting can take long, and another disk can take the number meanwhile: once more, right before the erase (or
	// before a resumed run uses the disk).
	if why := engine.IdentityRefusal(ctx, asHost{t}, d.name, *d.identity); why != "" {
		return d.refused(why)
	}
	d.accepted = "/dev/" + d.name
	return nil
}

// adopt makes the same checks and unmounts as prepare. The erase is partition's, which a resumed run does not call.
func (d *diskTarget) adopt(ctx context.Context, t tools) error { return d.prepare(ctx, t) }
