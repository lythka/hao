package write

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Boot is what starts the installer.
type Boot struct {
	OpenCore string // the target's ESP row (a tar), or the kit's assembly-source/esp folder
	Recovery string // the prepared BaseSystem.dmg
	Startup  string // installer-boot.tar: start the Recovery without a picker, with hao's first screen; empty: the picker
	Kexts    *Kexts // what OpenCore adds to the Recovery
	Log      bool   // OpenCore writes a log to the drive
}

const recoveryDir = "com.apple.recovery.boot"

// WriteBoot is work.StepBoot: OpenCore on EFI and the Recovery on HAOBOOT, flushed. Verify reads them back.
func (d *Drive) WriteBoot(ctx context.Context, rep *work.Report, b Boot) error {
	return d.stop(ctx, "the startup files could not be written to the USB drive", d.writeBoot(ctx, rep, b))
}

func (d *Drive) writeBoot(ctx context.Context, rep *work.Report, b Boot) error {
	if err := d.Check(ctx); err != nil {
		return err
	}
	e, c, sum, err := openCoreFiles(ctx, b)
	if err != nil {
		return err
	}
	recovery, err := os.Stat(b.Recovery)
	if err != nil {
		return err
	}
	total := recovery.Size()
	for _, f := range e.files {
		total += int64(len(f.data))
	}
	rep.Phase("writing", total)
	efi, boot := d.efi(), d.boot()
	for _, dir := range e.dirs {
		if err := efi.folder(dir); err != nil {
			return err
		}
	}
	put := func(rep *work.Report, v *volume, name string, data []byte) error {
		if _, err := v.put(ctx, rep, name, bytes.NewReader(data), meta{}); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	for _, f := range e.sorted() {
		if strings.HasPrefix(path.Base(f.name), "._") {
			continue
		}
		rep.Item(path.Base(f.name))
		if err := put(rep, efi, f.name, f.data); err != nil {
			return err
		}
	}
	rep.Item("BaseSystem.dmg")
	image := path.Join(recoveryDir, "BaseSystem.dmg")
	base, err := boot.copyPath(ctx, rep, b.Recovery, image, 0)
	if err != nil {
		return err
	}
	if err := put(nil, boot, path.Join(recoveryDir, ".contentDetails"), []byte(recoveryLabel)); err != nil {
		return err
	}
	if b.Startup != "" {
		for _, name := range []string{volumeIcon, path.Join(recoveryDir, volumeIcon)} {
			if err := put(nil, boot, name, e.get(volumeIcon).data); err != nil {
				return err
			}
		}
	}
	for _, v := range []*volume{efi, boot} {
		if err := v.flush(ctx); err != nil {
			return err
		}
		if err := v.dropAppleDouble(ctx); err != nil {
			return err
		}
	}
	info, err := boot.root.Lstat(image)
	if err != nil {
		return err
	}
	vars, err := dict(c, "NVRAM", "Add", nvBoot)
	if err != nil {
		return err
	}
	for k, v := range map[string]any{"basesystem_sha256": base, "basesystem_bytes": info.Size(), "opencore_sha256": sum,
		"boot_args": vars["boot-args"], "config_sha256": work.SHA256(e.get(configPath).data),
		"bootstrap_sha256":        work.SHA256(e.get(removablePath).data),
		"opencore_log":            c["Misc"].(map[string]any)["Debug"].(map[string]any)["Target"],
		"opencore_picker_timeout": c["Misc"].(map[string]any)["Boot"].(map[string]any)["Timeout"],
		"automatic_startup":       b.Startup != ""} {
		d.record[k] = v
	}
	rep.Note("OpenCore and the Recovery")
	return nil
}

// dropAppleDouble removes the ._ files macOS makes on FAT for what it cannot store there.
func (v *volume) dropAppleDouble(ctx context.Context) error {
	all, err := list(ctx, v.root, ".", systemName)
	if err != nil {
		return err
	}
	for _, e := range all {
		if strings.HasPrefix(path.Base(e.name), "._") && !e.info.IsDir() {
			if err := v.root.Remove(e.name); err != nil {
				return err
			}
		}
	}
	return nil
}
