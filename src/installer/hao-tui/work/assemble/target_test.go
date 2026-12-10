package assemble

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The whole-disk target, as pipeline/tests/test_golden_target.py DiskTargetTests has it: every refusal, in its order, and
// nothing but reads until the disk is accepted.

func diskConfig(t *testing.T) *Config {
	t.Helper()
	c, err := ParseConfig([]byte(`{"work": "/local/work", "size_bytes": 32768, "name": "Golden", "python": "/staged/python",
		"payload": "/staged/golden-payload", "kernel": "/staged/kernel", "kdk": "/staged/kdk", "fl": "/staged/fl",
		"esp": "/local/esp", "donor_tool": "/staged/tahoe-donors/make",
		"donors": {"native": "/local/native", "extensions": "/local/extensions", "driverkit": "/local/driverkit",
			"boot": "/local/boot", "recovery": "/local/recovery"},
		"hardware": {"tool": "/staged/hardware/apply", "artifact": "/staged/hardware"},
		"disk": "/dev/disk70", "confirm_disk": "disk70"}`))
	must(t, err)
	return c.with("disk_identity", identityJSON(fixtureIdentity))
}

func prepared(t *testing.T, c *Config, d *diskFake) (Target, *diskOnly, error) {
	t.Helper()
	target, err := targetFor(c)
	must(t, err)
	r := &diskOnly{disk: d}
	return target, r, target.prepare(context.Background(), toolsFor(r))
}

func TestAnEligibleDiskIsAcceptedAfterItsChecks(t *testing.T) {
	target, r, err := prepared(t, diskConfig(t), newDiskFake())
	must(t, err)
	want := []string{
		// engine.Refusal
		"diskutil info -plist disk70",
		"diskutil apfs list -plist",
		"diskutil info -plist /",
		"df -P /local/work /staged/python /staged/golden-payload /staged/kernel /staged/kdk /staged/fl /local/esp " +
			"/staged/tahoe-donors/make /local/native /local/extensions /local/driverkit /local/boot /local/recovery /staged/hardware",
		// the identity the person confirmed
		"diskutil info -plist disk70", "diskutil apfs list -plist", "diskutil list -plist disk70",
		// everything on it unmounted: its containers first
		"diskutil apfs list -plist",
		"diskutil unmountDisk disk72", "diskutil unmountDisk disk70",
		"mount",
		// the identity again, right before the erase
		"diskutil info -plist disk70", "diskutil apfs list -plist", "diskutil list -plist disk70",
	}
	if got := joined(r.calls); !reflect.DeepEqual(got, want) {
		t.Fatalf("commands:\n%s", strings.Join(got, "\n"))
	}
	if target.whole() != "/dev/disk70" || target.binding() != "/dev/disk70" || target.attached() != "" {
		t.Fatalf("whole %q", target.whole())
	}
	if espDevice(target) != "/dev/disk70s1" || storeOf(target) != "disk70s2" {
		t.Fatalf("esp %q store %q", espDevice(target), storeOf(target))
	}
	if got := string(pyjson.Dumps(target.record(), -1, false)); got != `{"kind": "disk", "disk": "/dev/disk70", "policy": "internal", "minimum_bytes": 32768, "accepted": true}` {
		t.Fatalf("record: %s", got)
	}
}

func TestEveryRefusalOfTheDiskTarget(t *testing.T) {
	usb := with(eligible(), "Internal", false, "BusProtocol", "USB")
	cases := []struct {
		name   string
		why    string
		config func(*Config) *Config
		disk   func(*diskFake)
	}{
		{name: "a slice", why: "not a whole disk name (diskN)", config: func(c *Config) *Config { return c.with("disk", "/dev/disk70s2") }},
		{name: "diskutil info fails", why: "the disk could not be read", disk: func(d *diskFake) { d.info = nil }},
		{name: "not a whole disk", why: "not a whole disk", disk: func(d *diskFake) { d.info = with(d.info, "WholeDisk", false) }},
		{name: "a disk image or RAM disk", why: "virtual (disk image / RAM disk)", disk: func(d *diskFake) { d.info = with(d.info, "VirtualOrPhysical", "Virtual") }},
		{name: "an external disk", why: "not internal", disk: func(d *diskFake) { d.info = with(d.info, "Internal", false) }},
		{name: "Removable", why: "removable", disk: func(d *diskFake) { d.info = with(d.info, "Removable", true) }},
		{name: "RemovableMedia", why: "removable", disk: func(d *diskFake) { d.info = with(d.info, "RemovableMedia", true) }},
		{name: "Ejectable", why: "removable", disk: func(d *diskFake) { d.info = with(d.info, "Ejectable", true) }},
		{name: "a USB disk", why: "USB", disk: func(d *diskFake) { d.info = with(d.info, "BusProtocol", "USB") }},
		{name: "the disk of the running system", why: "holds the running system", disk: func(d *diskFake) { d.root = "disk70s1" }},
		{name: "a container of the running system on the disk", why: "holds the running system", disk: func(d *diskFake) { d.root = "disk72s1s1" }},
		{name: "too small", why: "too small", disk: func(d *diskFake) { d.info = with(d.info, "TotalSize", int64(4096)) }},
		{name: "too small by the Size key", why: "too small", disk: func(d *diskFake) { d.info = with(d.info, "TotalSize", nil, "Size", int64(4096)) }},
		{name: "the work folder on the disk", why: "the drive the installer is running from", disk: func(d *diskFake) { d.df = map[string]string{"/local/work": "/dev/disk72s1"} }},
		{name: "an input on the disk", why: "the drive the installer is running from", disk: func(d *diskFake) { d.df = map[string]string{"/staged/kernel": "/dev/disk70s3"} }},
		{name: "another name typed", why: "not confirmed: confirm_disk must be disk70", config: func(c *Config) *Config { return c.with("confirm_disk", "disk7") }},
		{name: "no name typed", why: "not confirmed: confirm_disk must be disk70", config: func(c *Config) *Config { return c.with("confirm_disk", "") }},
		{name: "no identity", why: "not confirmed: the configuration has no identity", config: func(c *Config) *Config {
			raw := pyjson.Clone(c.raw).(*pyjson.Object)
			raw.Del("disk_identity")
			n, _ := newConfig(raw)
			return n
		}},
		{name: "another disk at the number, by its name", why: "not the disk that was confirmed (media changed)", config: func(c *Config) *Config {
			id := fixtureIdentity
			id.Media = "Other SSD"
			return c.with("disk_identity", identityJSON(id))
		}},
		{name: "another disk at the number, by its partitions", why: "not the disk that was confirmed (partitions changed)", config: func(c *Config) *Config {
			id := fixtureIdentity
			id.Partitions = []string{"AAAA"}
			return c.with("disk_identity", identityJSON(id))
		}},
		{name: "a disk diskutil cannot identify", why: "the disk could not be read", disk: func(d *diskFake) { d.info = with(d.info, "DeviceTreePath", nil) }},
		{name: "external policy, the internal disk", why: "internal: this command writes only to an external disk", config: func(c *Config) *Config { return c.with("disk_policy", "external") }},
		{name: "external policy, the running system", why: "holds the running system", config: func(c *Config) *Config { return c.with("disk_policy", "external") },
			disk: func(d *diskFake) { d.info, d.root = usb, "disk70s1" }},
		{name: "external policy, a virtual disk", why: "virtual", config: func(c *Config) *Config { return c.with("disk_policy", "external") },
			disk: func(d *diskFake) { d.info = with(usb, "VirtualOrPhysical", "Virtual") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, d := diskConfig(t), newDiskFake()
			if tc.config != nil {
				c = tc.config(c)
			}
			if tc.disk != nil {
				tc.disk(d)
			}
			target, r, err := prepared(t, c, d)
			if err == nil || !strings.Contains(err.Error(), tc.why) || !strings.HasSuffix(err.Error(), "; refusing") {
				t.Fatalf("got %v, want a refusal with %q", err, tc.why)
			}
			onlyReads(t, r.calls)
			if target.whole() != "" {
				t.Fatal("a refused disk was accepted")
			}
			if got := string(pyjson.Dumps(target.record().Get("accepted"), -1, false)); got != "false" {
				t.Fatalf("the record says accepted: %s", got)
			}
		})
	}
}

// The order of the rules: a disk with every fault is refused for the first one, and each one fixed shows the next.
func TestTheRefusalsComeInOrder(t *testing.T) {
	c := diskConfig(t).with("confirm_disk", "disk7")
	other := fixtureIdentity
	other.Media = "Other SSD"
	c = c.with("disk_identity", identityJSON(other))
	d := newDiskFake()
	d.info = with(d.info, "WholeDisk", false, "VirtualOrPhysical", "Virtual", "Internal", false, "Removable", true, "BusProtocol", "USB",
		"TotalSize", int64(4096))
	d.root = "disk70s1"
	d.df = map[string]string{"/local/work": "/dev/disk70s2"}
	steps := []struct {
		why string
		fix func()
	}{
		{"not a whole disk", func() { d.info = with(d.info, "WholeDisk", true) }},
		{"virtual", func() { d.info = with(d.info, "VirtualOrPhysical", "Physical") }},
		{"not internal", func() { d.info = with(d.info, "Internal", true) }},
		{"removable", func() { d.info = with(d.info, "Removable", false) }},
		{"USB", func() { d.info = with(d.info, "BusProtocol", "SATA") }},
		{"holds the running system", func() { d.root = "disk1s1s1" }},
		{"too small", func() { d.info = with(d.info, "TotalSize", int64(500e9)) }},
		{"the drive the installer is running from", func() { d.df = nil }},
		{"not confirmed: confirm_disk", func() { c = c.with("confirm_disk", "disk70") }},
		{"not the disk that was confirmed", func() { c = c.with("disk_identity", identityJSON(fixtureIdentity)) }},
	}
	for _, s := range steps {
		_, r, err := prepared(t, c, d)
		if err == nil || !strings.Contains(err.Error(), s.why) {
			t.Fatalf("got %v, want %q next", err, s.why)
		}
		onlyReads(t, r.calls)
		s.fix()
	}
	if _, _, err := prepared(t, c, d); err != nil {
		t.Fatalf("with every fault fixed: %v", err)
	}
}

func TestExternalPolicyTakesAnExternalUSBDisk(t *testing.T) {
	d := newDiskFake()
	d.info = with(d.info, "Internal", false, "BusProtocol", "USB", "Ejectable", true)
	id := fixtureIdentity
	id.Bus = "USB"
	c := diskConfig(t).with("disk_policy", "external").with("disk_identity", identityJSON(id))
	target, _, err := prepared(t, c, d)
	must(t, err)
	if got := target.record().Str("policy"); got != "external" {
		t.Fatal(got)
	}
	if _, err := targetFor(diskConfig(t).with("disk_policy", "either")); err == nil {
		t.Fatal("an unknown policy made a target")
	}
}

func TestARawDeviceNameIsTheSameDisk(t *testing.T) {
	_, _, err := prepared(t, diskConfig(t).with("disk", "/dev/rdisk70"), newDiskFake())
	must(t, err)
}

func TestAVolumeStillMountedStopsBeforeTheErase(t *testing.T) {
	d := newDiskFake()
	d.mounted = [][2]string{{"/dev/disk72s1", "/Volumes/Old Mac"}}
	target, _, err := prepared(t, diskConfig(t), d)
	if err == nil || err.Error() != "/dev/disk72s1 is still mounted at /Volumes/Old Mac" {
		t.Fatalf("got %v", err)
	}
	if target.whole() != "" {
		t.Fatal("accepted with a volume mounted")
	}
}

// Another disk takes the number while the old volumes are unmounted: the identity read right before the erase refuses it.
func TestASwapAfterTheChecksIsRefusedBeforePartitioning(t *testing.T) {
	d := newDiskFake()
	d.swapAfter = 1
	target, r, err := prepared(t, diskConfig(t), d)
	if err == nil || !strings.Contains(err.Error(), "not the disk that was confirmed (partitions changed)") {
		t.Fatalf("got %v", err)
	}
	if target.whole() != "" || d.listed != 2 {
		t.Fatalf("accepted %q after %d identity reads", target.whole(), d.listed)
	}
	calls := joined(r.calls)
	if at := len(calls) - 1; calls[at] != "diskutil list -plist disk70" || calls[at-3] != "mount" {
		t.Fatalf("the second identity read is not the last thing before the erase:\n%s", strings.Join(calls, "\n"))
	}
}

func TestAConfigurationNamesExactlyOneTarget(t *testing.T) {
	c := diskConfig(t)
	if _, err := targetFor(c.with("image", "/tmp/x.img")); err == nil || !strings.Contains(err.Error(), "exactly one target") {
		t.Fatalf("both: %v", err)
	}
	if _, err := targetFor(c.with("disk", "")); err == nil || !strings.Contains(err.Error(), "exactly one target") {
		t.Fatalf("neither: %v", err)
	}
	if target, err := targetFor(c.with("disk", "").with("image", "/tmp/x.img")); err != nil || target.Kind() != "image" || target.record() != nil {
		t.Fatalf("image: %v", err)
	}
	if target, _ := targetFor(c); target.Kind() != "disk" {
		t.Fatal("disk")
	}
}

// imageFake answers hdiutil for one image file.
type imageFake struct {
	image    string
	listedAs string // the image-path hdiutil info names for /dev/disk70
	calls    []recorded
}

func (f *imageFake) Run(_ context.Context, c Call) ([]byte, error) {
	f.calls = append(f.calls, recorded{Argv: c.Argv, Capture: c.Capture})
	switch strings.Join(c.Argv[:2], " ") {
	case "hdiutil attach":
		return plistBytes(map[string]any{"system-entities": []any{map[string]any{"dev-entry": "/dev/disk70"}, map[string]any{"dev-entry": "/dev/disk70s1"}}}), nil
	case "hdiutil info":
		return plistBytes(map[string]any{"images": []any{map[string]any{"image-path": f.listedAs,
			"system-entities": []any{map[string]any{"dev-entry": "/dev/disk70"}}}}}), nil
	}
	return nil, nil
}

func TestTheImageTargetMakesANewFileAndAttachesIt(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "sub", "target.img")
	f := &imageFake{image: image, listedAs: image}
	target := &imageTarget{image: image, size: 32768}
	must(t, target.prepare(context.Background(), toolsFor(f)))
	if st, err := os.Stat(image); err != nil || st.Size() != 32768 {
		t.Fatalf("the image: %v", err)
	}
	want := []string{"hdiutil attach -imagekey diskimage-class=CRawDiskImage -nomount -plist " + image, "hdiutil info -plist"}
	if got := joined(f.calls); !reflect.DeepEqual(got, want) {
		t.Fatalf("commands: %v", got)
	}
	if target.whole() != "/dev/disk70" || target.attached() != "/dev/disk70" || target.binding() != image {
		t.Fatalf("whole %q", target.whole())
	}
	must(t, target.release(context.Background(), toolsFor(f)))
	if got := joined(f.calls)[2]; got != "hdiutil detach /dev/disk70" || target.attached() != "" {
		t.Fatalf("release: %q", got)
	}
	// Darwin 26+ releases with diskutil eject
	f27 := &imageFake{image: image, listedAs: image}
	t27 := &imageTarget{image: image, size: 32768, darwin: 27}
	must(t, t27.adopt(context.Background(), toolsFor(f27)))
	must(t, t27.release(context.Background(), toolsFor(f27)))
	if got := joined(f27.calls)[2]; got != "diskutil eject /dev/disk70" || t27.attached() != "" {
		t.Fatalf("Darwin 27 release: %q", got)
	}
}

func TestAnExistingImageIsNotOverwrittenOrAttached(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "target.img")
	must(t, os.WriteFile(image, []byte("preserved"), 0o644))
	f := &imageFake{image: image, listedAs: image}
	err := (&imageTarget{image: image, size: 32768}).prepare(context.Background(), toolsFor(f))
	if err == nil || len(f.calls) != 0 {
		t.Fatalf("got %v after %d commands", err, len(f.calls))
	}
	if got, _ := os.ReadFile(image); string(got) != "preserved" {
		t.Fatalf("the image was changed: %q", got)
	}
	// nor through a link to a file that is not there yet
	link := filepath.Join(dir, "link.img")
	must(t, os.Symlink(filepath.Join(dir, "new.img"), link))
	if err := (&imageTarget{image: link, size: 1}).prepare(context.Background(), toolsFor(f)); err == nil {
		t.Fatal("an image was made through a link")
	}
}

// What attach answers is not enough: the disk has to be listed for this very file.
func TestADiskThatIsNotThisImageIsNotUsed(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "target.img")
	f := &imageFake{image: image, listedAs: filepath.Join(dir, "another.img")}
	target := &imageTarget{image: image, size: 4096}
	err := target.prepare(context.Background(), toolsFor(f))
	if err == nil || !strings.Contains(err.Error(), "is not listed as the image file") || target.whole() != "" {
		t.Fatalf("got %v, whole %q", err, target.whole())
	}
	if err := (&imageTarget{image: filepath.Join(dir, "none.img")}).adopt(context.Background(), toolsFor(f)); err == nil ||
		!strings.Contains(err.Error(), "no image to resume") {
		t.Fatalf("adopting no image: %v", err)
	}
}

func TestTheIdentityIsEnginesOwn(t *testing.T) {
	r := &diskOnly{disk: newDiskFake()}
	id, err := engine.IdentityOf(context.Background(), asHost{toolsFor(r)}, "disk70")
	must(t, err)
	if !reflect.DeepEqual(id, fixtureIdentity) {
		t.Fatalf("identity: %+v", id)
	}
	back, err := identityOf(identityJSON(id))
	must(t, err)
	if !reflect.DeepEqual(*back, id) {
		t.Fatalf("it does not read back: %+v", back)
	}
}

type runnerFunc func(context.Context, Call) ([]byte, error)

func (fn runnerFunc) Run(ctx context.Context, c Call) ([]byte, error) { return fn(ctx, c) }

func TestImageAdoptPrefersPhysicalGPTDiskOverSynthesizedAPFS(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "target.img")
	must(t, os.WriteFile(image, make([]byte, 4096), 0o644))

	// Simulate macOS 27 hdiutil attach listing the synthesized APFS container (/dev/disk35)
	// before the physical GPT whole disk (/dev/disk33).
	r := runnerFunc(func(_ context.Context, c Call) ([]byte, error) {
		switch {
		case has(c.Argv, "hdiutil", "attach"):
			return plistBytes(map[string]any{
				"system-entities": []any{
					map[string]any{"dev-entry": "/dev/disk35", "content-hint": "EF57347C-0000-11AA-AA11-00306543ECAC"},
					map[string]any{"dev-entry": "/dev/disk35s1", "content-hint": "41504653-0000-11AA-AA11-00306543ECAC"},
					map[string]any{"dev-entry": "/dev/disk33", "content-hint": "GUID_partition_scheme"},
					map[string]any{"dev-entry": "/dev/disk33s1", "content-hint": "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"},
					map[string]any{"dev-entry": "/dev/disk33s2", "content-hint": "7C3457EF-0000-11AA-AA11-00306543ECAC"},
				},
			}), nil
		case has(c.Argv, "hdiutil", "info"):
			return plistBytes(map[string]any{
				"images": []any{
					map[string]any{
						"image-path": image,
						"writeable":  true,
						"system-entities": []any{
							map[string]any{"dev-entry": "/dev/disk35"},
							map[string]any{"dev-entry": "/dev/disk33"},
							map[string]any{"dev-entry": "/dev/disk33s1"},
							map[string]any{"dev-entry": "/dev/disk33s2"},
						},
					},
				},
			}), nil
		default:
			return nil, nil
		}
	})
	target := &imageTarget{image: image, size: 4096, darwin: 27}
	must(t, target.adopt(context.Background(), toolsFor(r)))
	if target.whole() != "/dev/disk33" {
		t.Fatalf("adopted %q, want /dev/disk33 (physical GPT disk, not synthesized APFS /dev/disk35)", target.whole())
	}
	if storeOf(target) != "disk33s2" || espDevice(target) != "/dev/disk33s1" {
		t.Fatalf("store=%q esp=%q", storeOf(target), espDevice(target))
	}
}
