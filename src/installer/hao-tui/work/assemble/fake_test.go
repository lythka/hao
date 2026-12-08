package assemble

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// The fakes are the ones of pipeline/tests (test_golden_image.py FakeCommands, test_golden_target.py DiskCommands),
// with the same answers: no test here starts a command.

// recorded is one command a test saw.
type recorded struct {
	Argv    []string
	Env     map[string]string
	Capture bool
}

// failed is a command the fake lets fail, as subprocess.CalledProcessError(19).
type failed struct{ argv []string }

func (f failed) Error() string { return strings.Join(f.argv, " ") + ": exit status 19" }
func (failed) ExitCode() int   { return 19 }

func plistBytes(v map[string]any) []byte { return engine.EncodePlist(v) }

// The disk of test_golden_target.py: an internal SATA SSD, 500 GB, with an old install on it.
func eligible() map[string]any {
	return map[string]any{"WholeDisk": true, "Internal": true, "VirtualOrPhysical": "Physical", "Removable": false,
		"RemovableMedia": false, "Ejectable": false, "BusProtocol": "SATA", "TotalSize": int64(500e9), "MediaName": "Fixture SSD",
		"DeviceTreePath": "IODeviceTree:/PCI0@0/SATA@1F,2/PRT0@0/PMP@0"}
}

func with(m map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == nil {
			delete(out, kv[i].(string))
		} else {
			out[kv[i].(string)] = kv[i+1]
		}
	}
	return out
}

var fixtureIdentity = engine.Identity{Media: "Fixture SSD", Size: 500e9, Bus: "SATA", Path: "IODeviceTree:/PCI0@0/SATA@1F,2/PRT0@0/PMP@0",
	Partitions: []string{"C0DE-0002", "E5A1-0001"}}

// diskFake answers what a whole-disk target reads: the disk, the running root, df and mount. disk70 holds an old install
// (container disk72 on disk70s2) until partitionDisk replaces it.
type diskFake struct {
	info        map[string]any // nil: diskutil info fails
	root        string
	df          map[string]string
	mounted     [][2]string
	swapAfter   int // from the read after this many, another disk has the number; 0: never
	listed      int
	partitioned bool
}

func newDiskFake() *diskFake { return &diskFake{info: eligible(), root: "disk1s1s1"} }

// answer is the output for ARGV; ok false when the command is not one of the disk's.
func (d *diskFake) answer(argv []string) (out []byte, ok bool, err error) {
	j := strings.Join(argv, " ")
	switch {
	case j == "diskutil info -plist /":
		return plistBytes(map[string]any{"DeviceIdentifier": d.root, "APFSContainerReference": "disk1"}), true, nil
	case j == "diskutil info -plist disk70":
		if d.info == nil {
			return nil, true, failed{argv}
		}
		return plistBytes(d.info), true, nil
	case j == "diskutil apfs list -plist" && !d.partitioned:
		return plistBytes(map[string]any{"Containers": []any{
			map[string]any{"ContainerReference": "disk1", "PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk0s2"}}, "Volumes": []any{}},
			map[string]any{"ContainerReference": "disk72", "PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk70s2"}}, "Volumes": []any{}},
		}}), true, nil
	case len(argv) > 1 && argv[0] == "df" && argv[1] == "-P":
		text := "Filesystem 512-blocks Used Available Capacity Mounted on\n"
		for _, p := range argv[2:] {
			dev := "/dev/disk1s5"
			if v, ok := d.df[p]; ok {
				dev = v
			}
			text += fmt.Sprintf("%s 1 1 1 1%% %s\n", dev, p)
		}
		return []byte(text), true, nil
	case j == "mount":
		text := ""
		for _, row := range append([][2]string{{"/dev/disk1s1s1", "/"}, {"/dev/disk1s5", "/System/Volumes/Data"}}, d.mounted...) {
			text += fmt.Sprintf("%s on %s (apfs, local)\n", row[0], row[1])
		}
		return []byte(text), true, nil
	case j == "diskutil list -plist disk70":
		d.listed++
		parts := []any{map[string]any{"DeviceIdentifier": "disk70s1", "DiskUUID": "E5A1-0001"},
			map[string]any{"DeviceIdentifier": "disk70s2", "DiskUUID": "C0DE-0002"}}
		if d.swapAfter > 0 && d.listed > d.swapAfter {
			parts = []any{map[string]any{"DeviceIdentifier": "disk70s1", "DiskUUID": "0THER-0001"}}
		}
		return plistBytes(map[string]any{"AllDisksAndPartitions": []any{map[string]any{"DeviceIdentifier": "disk70", "Partitions": parts}}}), true, nil
	case len(argv) > 1 && argv[0] == "diskutil" && argv[1] == "unmountDisk":
		return nil, true, nil
	case len(argv) > 1 && argv[0] == "diskutil" && argv[1] == "partitionDisk":
		d.partitioned = true
	}
	return nil, false, nil
}

// diskOnly is a Runner with nothing but a disk: for the target's own tests.
type diskOnly struct {
	disk  *diskFake
	calls []recorded
}

func (r *diskOnly) Run(_ context.Context, c Call) ([]byte, error) {
	r.calls = append(r.calls, recorded{Argv: slices.Clone(c.Argv), Env: c.Env, Capture: c.Capture})
	out, _, err := r.disk.answer(c.Argv)
	return out, err
}

func argvs(calls []recorded) [][]string {
	out := make([][]string, len(calls))
	for i, c := range calls {
		out[i] = c.Argv
	}
	return out
}

func joined(calls []recorded) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = strings.Join(c.Argv, " ")
	}
	return out
}

// fixedClock counts seconds from a fixed moment: no test reads the wall clock.
func fixedClock() func() time.Time {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	return func() time.Time { at = at.Add(time.Second); return at }
}

func toolsFor(r Runner) *commands { return &commands{runner: r, now: fixedClock()} }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// reads are the commands a refused disk may have seen.
var reads = []string{"diskutil info -plist", "diskutil apfs list -plist", "diskutil list -plist", "df -P", "mount"}

func onlyReads(t *testing.T, calls []recorded) {
	t.Helper()
	for _, c := range joined(calls) {
		if !slices.ContainsFunc(reads, func(r string) bool { return c == r || strings.HasPrefix(c, r+" ") }) {
			t.Errorf("a refused disk saw %q", c)
		}
	}
}

// fixtureConfig is the configuration of test_golden_image.py's setUp, with its files under ROOT.
func fixtureConfig(t *testing.T, root string) *Config {
	t.Helper()
	text := `{"image": "ROOT/output.img", "work": "ROOT/work", "size_bytes": 32768, "name": "Golden",
 "python": "/staged/python", "layout_helper": "/staged/layout.py", "pristine_script": "/staged/pristine.sh",
 "payload": "/staged/golden-payload", "kernel": "/staged/kernel", "kdk": "/staged/kdk", "kdk_preparer": "/staged/kdk-preparer.py",
 "fl": "/staged/fl", "donor_tool": "/staged/tahoe-donors/make",
 "donors": {"native": "ROOT/native", "extensions": "ROOT/extensions", "driverkit": "ROOT/driverkit", "boot": "ROOT/boot", "recovery": "ROOT/recovery"},
 "esp": "ROOT/esp",
 "hardware": {"tool": "/staged/hardware/apply", "artifact": "/staged/hardware"},
 "hooks": [{"name": "darwin27-kernel", "kc_hook": "/staged/kernel/kc-hook.sh"},
           {"name": "golden-gate-userspace", "kc_hook": "/staged/userspace/kc-hook.sh"},
           {"name": "hao", "kc_hook": "/staged/hao/kc-hook.sh"},
           {"name": "selectors", "kc_hook": "/staged/selectors/kc-hook.sh"},
           {"name": "metal", "kc_hook": "/staged/metal/kc-hook.sh"}],
 "posts": [{"name": "esp", "script": "/staged/posts/esp/apply.sh", "folder": "/staged/posts/esp"}],
 "environment": {"PYTHONPATH": "/staged/site", "OCLP": "/staged/oclp"}}`
	c, err := ParseConfig([]byte(strings.ReplaceAll(text, "ROOT", root)))
	must(t, err)
	return c
}

// The environment test_golden_target.py records its commands in.
var fixtureEnviron = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=/var/root", "LANG=C"}
