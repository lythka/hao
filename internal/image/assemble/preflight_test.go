package assemble

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

func TestAssemblePreflightCatchesMissingRosettaBeforeLayout(t *testing.T) {
	b, w := firstLayers(t)
	b.darwin = 27
	b.Config.kitDir = "/kit"
	b.Config = b.Config.with("hooks", []any{
		pyjson.New().Set("name", "darwin27-kernel").Set("folder", "/staged/k").Set("kc_hook", "/staged/k/kc-hook.sh"),
	})
	w.config = b.Config
	w.fail = func(a []string) bool { return has(a, "arch", "-x86_64") }
	err := began(t, b)
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.What, "Rosetta") {
		t.Fatalf("expected Rosetta Stop, got %v", err)
	}
	if index(joined(w.calls), "hdiutil attach") >= 0 || index(joined(w.calls), "diskutil partitionDisk") >= 0 {
		t.Fatalf("layout ran despite preflight failure:\n%s", strings.Join(joined(w.calls), "\n"))
	}
}

func TestRefreshMountMatchesSymlinkedMountPoint(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realMnt := filepath.Join(base, "real", "mnt", "preboot")
	if err := os.MkdirAll(realMnt, 0o755); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "real"), linkRoot); err != nil {
		t.Fatal(err)
	}
	b, w := firstLayers(t)
	w.volumes = append(w.volumes, &fakeVolume{device: "disk71s3", uuid: "PREBOOT-UUID", name: "Preboot", roles: []string{"Preboot"}, mount: realMnt})
	a, _, err := b.prepare()
	if err != nil {
		t.Fatal(err)
	}
	a.cmd = &commands{runner: w, now: b.now}
	a.devices["preboot"] = "disk71s3"
	a.mounts["preboot"] = filepath.Join(linkRoot, "mnt", "preboot")
	if err := a.refreshMount(context.Background(), "preboot"); err != nil {
		t.Fatalf("refreshMount failed: %v", err)
	}
	calls := joined(w.calls)
	if index(calls, "diskutil unmount") >= 0 || index(calls, "diskutil mount") >= 0 {
		t.Fatalf("refreshMount remounted symlink-equivalent mount point:\n%s", strings.Join(calls, "\n"))
	}
}

func TestAssemblePreflightLogsPassedChecks(t *testing.T) {
	b, w := firstLayers(t)
	b.darwin = 27
	b.machine = "arm64"
	b.Config.kitDir = "/kit"
	b.Config = b.Config.with("hooks", []any{
		pyjson.New().Set("name", "darwin27-kernel").Set("folder", "/staged/k").Set("kc_hook", "/staged/k/kc-hook.sh"),
	})
	w.config = b.Config
	w.fail = func(a []string) bool { return has(a, "hdiutil", "attach") }
	plan, err := b.Plan()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	j := jobs.Begin(context.Background(), plan, b.Run)
	for batch := range j.Events() {
		for _, ev := range batch {
			if l, ok := ev.(work.Line); ok {
				lines = append(lines, l.Text)
			}
		}
	}
	_ = j.Wait()
	found := false
	for _, l := range lines {
		if strings.Contains(l, "preflight: ok (rosetta)") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected preflight ok log line, got:\n%s", strings.Join(lines, "\n"))
	}
}
