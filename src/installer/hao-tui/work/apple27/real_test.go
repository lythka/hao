package apple27

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// inputRow is the sha256 and the path of an input row (pipeline/inputs).
func inputRow(t *testing.T, top, row string) (Pin, string) {
	t.Helper()
	for _, dir := range []string{"golden/26B131", "common"} {
		b, err := os.ReadFile(filepath.Join(top, "pipeline/inputs", dir, row))
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(b)) {
			if f := strings.Fields(line); len(f) == 2 && !strings.HasPrefix(line, "#") {
				return Pin{SHA256: f[0]}, filepath.Join(top, f[1])
			}
		}
	}
	t.Fatalf("no input row %s", row)
	return Pin{}, ""
}

// TestApplesFiles makes every part from Apple's real restore image and compares it with its input row: HAO_APPLE27_OUT is
// a folder with 30 GB free, and the checkout's store has the restore image and the ipsw tool. It asks Apple for the keys.
func TestApplesFiles(t *testing.T) {
	out := os.Getenv("HAO_APPLE27_OUT")
	if out == "" {
		t.Skip("HAO_APPLE27_OUT is not set")
	}
	top, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Work: filepath.Join(out, "work"), Commit: "test"}
	c.IPSWPin, c.IPSW = inputRow(t, top, "ipsw_27_0")
	c.ToolPin, c.Tool = inputRow(t, top, "ipsw_tool")
	if err := os.MkdirAll(c.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(out, "payload")
	system, base := filepath.Join(dir, "filesystem.dmg"), filepath.Join(out, "basesystem.dmg")
	images, _ := inputRow(t, top, "golden_gate_userspace")
	images.Size = 23723137636 // what the five files add up to: the progress ends at its total
	m := New(c)
	defer m.Close()

	end, _, err := step(t, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, images) },
		func(p work.Progress, j *work.Job) {
			if p.Phase == "writing" && p.Done > 2e9 {
				j.Stop()
			}
		})
	if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) || len(names(t, dir)) != 0 {
		t.Fatalf("stopped in the System image: %v, %v, left %v", end.State, err, names(t, dir))
	}

	basePin, _ := inputRow(t, top, "golden_gate_basesystem")
	artPin, _ := inputRow(t, top, "golden_gate_installer_art")
	kernelPin, _ := inputRow(t, top, "darwin27_kernel")
	for _, part := range []struct {
		row string
		pin Pin
		fn  func(context.Context, *work.Report) error
	}{
		{"golden_gate_userspace", images, func(ctx context.Context, r *work.Report) error { return m.Userspace(ctx, r, dir, images) }},
		{"golden_gate_basesystem", basePin, func(ctx context.Context, r *work.Report) error { return m.BaseSystem(ctx, r, base, basePin) }},
		{"golden_gate_installer_art", artPin, func(ctx context.Context, r *work.Report) error {
			return m.InstallerArt(ctx, r, base, filepath.Join(out, "art.tar"), artPin)
		}},
		{"darwin27_kernel", kernelPin, func(ctx context.Context, r *work.Report) error {
			return m.Kernel(ctx, r, system, filepath.Join(out, "kernel"), kernelPin)
		}},
	} {
		start, item, since := time.Now(), "", time.Now()
		show := func(next string) {
			if item != "" && item != next {
				t.Logf("  %-45s %6.1f s", item, time.Since(since).Seconds())
			}
			if item != next {
				item, since = next, time.Now()
			}
		}
		end, last, err := step(t, part.fn, func(p work.Progress, _ *work.Job) {
			if part.row == "golden_gate_userspace" {
				show(p.Phase + " " + p.Item)
			}
		})
		show("")
		t.Logf("%s: %v in %.1f s, %d bytes counted of %d, sha256 %s", part.row, end.State, time.Since(start).Seconds(), last.Done, last.Total, part.pin.SHA256)
		if err != nil || end.State != work.Done || last.Total > 0 && last.Done != last.Total {
			t.Fatalf("%s: %v", part.row, err)
		}
	}
	for _, image := range []string{system, base} {
		if isAttached(t, image) {
			t.Errorf("%s is still attached", image)
		}
	}
}
