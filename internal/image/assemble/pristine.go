package assemble

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// PristineConfig builds a zero-modification macOS 27 raw image using only the architecture-agnostic
// base layers of work/assemble: layout, golden-system, group-volumes, Data template, and firmlink
// anchor/target preparation (no Tahoe donors, no KDK, no OCLP hardware, no recipes, no posts).
type PristineConfig struct {
	Payload  string // folder holding macOS 27 filesystem.dmg
	VolGroup string // absolute path to volgroup helper
	Image    string // destination raw .img file (must not exist)
	Work     string // new working folder for mount points and metadata records
	Name     string // APFS System volume name (default "macOS")
	Size     int64  // raw image size in bytes (default 80 GiB)
	Runner   Runner // nil uses System{}
	Say      func(string)
	enter    func(mount, device string) (*os.Root, error) // nil verifies real mount device; tests override
}

// AssemblePristine creates a zero-modification macOS 27 image through the exact same assembler
// code paths as a full build, for direct parity comparison against a pristine Apple Silicon install.
func AssemblePristine(ctx context.Context, cfg PristineConfig) (err error) {
	if cfg.Payload == "" || cfg.VolGroup == "" || cfg.Image == "" || cfg.Work == "" {
		return errors.New("pristine assembly requires Payload, VolGroup, Image, and Work")
	}
	if cfg.Name == "" {
		cfg.Name = "macOS"
	}
	if cfg.Size <= 0 {
		cfg.Size = 80 << 30
	}
	if cfg.Runner == nil {
		cfg.Runner = System{}
	}
	say := cfg.Say
	if say == nil {
		say = func(string) {}
	}
	raw := pyjson.New().
		Set("work", cfg.Work).
		Set("image", cfg.Image).
		Set("size_bytes", cfg.Size).
		Set("name", cfg.Name).
		Set("payload", cfg.Payload).
		Set("volgroup", cfg.VolGroup).
		Set("finish", []any{"firmlinks", "snapshot"})
	c, err := newConfig(raw)
	if err != nil {
		return err
	}
	b := &Build{
		Config:   c,
		Runner:   cfg.Runner,
		CheckKit: Unchecked("zero-modification pristine parity build"),
		VolGroup: cfg.VolGroup,
		enter:    cfg.enter,
	}
	a, _, err := b.prepare()
	if err != nil {
		return err
	}
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	if err := os.MkdirAll(filepath.Dir(a.work), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(a.work, 0o755); err != nil {
		return err
	}
	a.cmd = &commands{runner: b.Runner, work: a.work, now: b.now, say: say}

	defer func() {
		if cleanup := a.close(context.WithoutCancel(ctx)); len(cleanup) > 0 && err == nil {
			err = errors.New(strings.Join(cleanup, "; "))
		}
	}()

	plan := work.Plan{
		Title: "Pristine macOS 27 parity image",
		Steps: []work.Step{
			{ID: "layout", Name: "Disk layout"},
			{ID: "golden-system", Name: "macOS 27 System"},
			{ID: "group-volumes", Name: "Volumes"},
			{ID: "golden-data", Name: "Data template and firmlinks"},
		},
	}
	job := jobs.Begin(ctx, plan, func(run *jobs.Run) error {
		a.run = run
		for _, st := range []struct {
			id work.StepID
			fn func(context.Context, *work.Report) error
		}{
			{"layout", a.create},
			{"golden-system", a.system},
			{"group-volumes", a.groupVolumes},
			{"golden-data", a.pristineDataAndFirmlinks},
		} {
			say("step: " + string(st.id))
			if err := run.Step(st.id, st.fn); err != nil {
				return err
			}
		}
		return nil
	})
	for range job.Events() {
	}
	return job.Wait()
}

// pristineDataAndFirmlinks runs only the architecture-agnostic macOS 27 parts of golden-finalize:
// enableOwnership on Data, copy System/Library/Templates/Data via copyDataTemplate, prepare Data
// firmlink targets, record deferred firmlinks, verify set-ID files, and sync.
func (a *assembler) pristineDataAndFirmlinks(ctx context.Context, rep *work.Report) error {
	sys, data := a.mounts["system"], a.mounts["data"]
	if err := a.cmd.run(ctx, "diskutil", "enableOwnership", data); err != nil {
		return err
	}
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	dataRoot, err := a.root(ctx, "data")
	if err != nil {
		return err
	}
	links, err := firmlinks(system)
	if err != nil {
		return err
	}
	rep.Item("Data template")
	if err := a.copyDataTemplate(ctx, system, filepath.Join(sys, "System/Library/Templates/Data"), data, dataRoot); err != nil {
		return err
	}
	rep.Item("firmlinks")
	var listed strings.Builder
	for _, l := range links {
		if _, err := system.Lstat(l.source[1:]); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if st, err := dataRoot.Stat(l.target); err != nil || !st.IsDir() {
			if err := dataRoot.MkdirAll(l.target, 0o755); err != nil {
				return err
			}
			if err := dataRoot.Chmod(l.target, 0o755); err != nil {
				return err
			}
		}
		fmt.Fprintf(&listed, "%s\t%s\n", l.source, l.target)
	}
	if err := os.WriteFile(filepath.Join(a.work, firmlinksFile), []byte(listed.String()), 0o644); err != nil {
		return err
	}
	if raw, err := os.ReadFile(filepath.Join(a.work, "set-id.json")); err == nil {
		if expected, perr := parseSetID(raw); perr == nil {
			if bad := checkSetID(expected, system); len(bad) > 0 {
				return fmt.Errorf("%d set-ID files differ: %s", len(bad), strings.Join(bad[:min(8, len(bad))], "; "))
			}
		}
	}
	return a.cmd.run(ctx, "sync")
}
