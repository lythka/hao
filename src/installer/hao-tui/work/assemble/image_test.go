package assemble

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The first three layers on a real image file in the builder VM, with the real hdiutil and diskutil: HAO_ASSEMBLE_IMAGE=DIR makes
// an image (8 GB, sparse: it takes what is written) and a small source image in DIR, attaches them, and detaches them at the end. It touches no other
// disk: every device it names comes from its own hdiutil attach, checked against the image file. Without root it gets as
// far as an ordinary account can; what it reaches is logged.
func TestTheFirstLayersOnARealImage(t *testing.T) {
	dir := os.Getenv("HAO_ASSEMBLE_IMAGE")
	if dir == "" {
		t.Skip("set HAO_ASSEMBLE_IMAGE to a folder for the image files")
	}
	// Changes to APFS volumes belong in the builder VM: a failed one can leave an image's container busy until a restart.
	// HAO_VOLGROUP names the built volgroup (src/build volgroup). It needs root.
	if v, err := unix.SysctlUint32("kern.hv_vmm_present"); err != nil || v != 1 {
		t.Fatal("this test changes APFS volumes: it runs only in the builder VM")
	}
	dir, err := os.MkdirTemp(dir, "image-test-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// the source: a small "macOS 27 System" as a read-only image
	tree := filepath.Join(dir, "tree")
	must(t, os.Mkdir(tree, 0o755))
	testAltName(t)
	must(t, goldenSource(tree))
	payload := filepath.Join(dir, "payload")
	must(t, os.Mkdir(payload, 0o755))
	if out, err := exec.Command("/usr/bin/hdiutil", "create", "-srcfolder", tree, "-fs", "APFS", "-format", "UDRO", "-volname", "Golden",
		filepath.Join(payload, "filesystem.dmg")).CombinedOutput(); err != nil {
		t.Fatalf("hdiutil create: %s%v", out, err)
	}
	c := fixtureConfig(t, dir).with("payload", payload).with("size_bytes", 8<<30) // sparse; diskutil makes an EFI partition only on a disk of some size
	b := &Build{Config: c, Runner: logged{t}, CheckKit: Unchecked("a test"), VolGroup: os.Getenv("HAO_VOLGROUP"), Source: "test", layers: map[string]layerFunc{}}
	reached := "nothing"
	for _, l := range Layers {
		b.layers[l.Name] = func(*assembler, context.Context, *work.Report) error { return nil }
	}
	for _, name := range []string{"layout", "golden-system", "group-volumes"} {
		b.layers[name] = func(a *assembler, ctx context.Context, rep *work.Report) error {
			if err := layerFuncs[name](a, ctx, rep); err != nil {
				return err
			}
			reached = name
			if name == "group-volumes" {
				t.Logf("group %s; volumes %v; UUIDs %v", a.group, a.devices, a.uuids)
			}
			return nil
		}
	}
	err = began(t, b)
	t.Logf("reached: %s; the build ended with: %v", reached, err)
	if out, _ := exec.Command("/usr/bin/hdiutil", "info").Output(); strings.Contains(string(out), dir) {
		t.Errorf("an image of this test is still attached:\n%s", out)
	}
	if record, rerr := ReadPrior(c.Work); rerr == nil {
		t.Logf("record: status %s, attached %v", record.raw.Str("status"), record.raw.Get("attached_device"))
	}
}

// logged is System with every command in the test's log.
type logged struct{ t *testing.T }

func (l logged) Run(ctx context.Context, c Call) ([]byte, error) {
	out, err := System{}.Run(ctx, c)
	if err != nil && has(c.Argv, "diskutil", "enableOwnership") && strings.Contains(err.Error(), "must be root") {
		// the one thing in these layers only root may do; the volume then ignores owners, which this test does not look at
		l.t.Logf("$ %s\n  left out: %v", strings.Join(c.Argv, " "), err)
		return out, nil
	}
	if err != nil {
		l.t.Logf("$ %s\n  %v", strings.Join(c.Argv, " "), err)
	} else {
		l.t.Logf("$ %s", strings.Join(c.Argv, " "))
	}
	return out, err
}
