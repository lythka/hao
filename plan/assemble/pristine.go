package assemble

import (
	"context"
	"errors"
	"fmt"

	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/plan/jobs"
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

func init() {
	layerFuncs["golden-data"] = (*assembler).pristineDataAndFirmlinks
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
		order:    append(Layers[:groupLayer+1:groupLayer+1], Layer{"golden-data", "Data template and firmlinks", ""}),
	}
	plan, err := b.Plan()
	if err != nil {
		return err
	}
	job := jobs.Begin(ctx, plan, b.Run)
	for batch := range job.Events() {
		for _, ev := range batch {
			switch e := ev.(type) {
			case work.Start:
				if e.Step != stepCheckKit {
					say("step: " + string(e.Step))
				}
			case work.Line:
				say(e.Text)
			}
		}
	}
	return job.Wait()
}

// pristineDataAndFirmlinks runs only the architecture-agnostic macOS 27 parts of golden-finalize:
// enableOwnership on Data, copy System/Library/Templates/Data via copyDataTemplate, prepare Data
// firmlink targets, record deferred firmlinks, verify set-ID files, and sync.
func (a *assembler) pristineDataAndFirmlinks(ctx context.Context, rep *work.Report) error {
	data := a.mounts["data"]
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
	if err := a.installData(ctx, rep, system, dataRoot, links); err != nil {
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
