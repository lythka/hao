package write

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Bundle is a finished image for a drive that carries one instead of the installation files.
type Bundle struct {
	Folder  string // ssdimg bundle: IMAGE, index.bin, stream.NNN, head.bin
	Hao     string
	Release string
	Record  Record
	// Check reads the bundle and checks every chunk: ImageTool. The same code reads it on the MacBook Pro.
	Check func(ctx context.Context, folder string) error
}

// ImageTool is `ssdimg bundle-check` of the hao in TOP, run with PYTHON (3.14: the chunks are zstd).
func ImageTool(h engine.Host, python, top string) func(context.Context, string) error {
	return func(ctx context.Context, folder string) error {
		_, err := h.Run(ctx, python, "-I", filepath.Join(top, "tools/bin/ssdimg"), "bundle-check", folder)
		return err
	}
}

// WriteBundle is work.StepWrite for a drive with a finished image: hao, the image's folder at the top of HAO, where the
// installer looks for it, the release and stick.json. The image is checked here before it is copied; what was read is
// what was checked when its files did not change in between, and Verify compares the drive with what was read.
func (d *Drive) WriteBundle(ctx context.Context, rep *work.Report, b Bundle) error {
	return d.stop(ctx, "the macOS image could not be written to the USB drive", d.writeBundle(ctx, rep, b))
}

func (d *Drive) writeBundle(ctx context.Context, rep *work.Report, b Bundle) error {
	if err := d.Check(ctx); err != nil {
		return err
	}
	name := filepath.Base(filepath.Clean(b.Folder))
	if name == "hao" || name == "kit" || skippedTop(name) { // the manifest would not cover it, or it would mix with ours
		return fmt.Errorf("an image cannot be named %q", name)
	}
	before, err := openSource(ctx, b.Folder, skipNames([]string{".DS_Store"}))
	if err != nil {
		return err
	}
	defer before.root.Close()
	rep.Item("checking the image")
	if err := b.Check(ctx, b.Folder); err != nil {
		return fmt.Errorf("the image %s does not check: %w", b.Folder, err)
	}
	image, err := before.root.ReadFile("IMAGE")
	if err != nil {
		return err
	}
	keys := map[string]string{}
	for line := range strings.Lines(string(image)) {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\n"), "="); ok {
			keys[k] = v
		}
	}
	if keys["format"] != "ssdstream1" {
		return fmt.Errorf("%s is not an image of hao's", b.Folder)
	}
	hao, err := d.openHao(ctx, b.Hao)
	if err != nil {
		return err
	}
	defer hao.root.Close()
	v := d.kit()
	rep.Phase("writing", bytesOf(hao.entries)+bytesOf(before.entries))
	if _, err := v.copyTree(ctx, rep, hao, "hao", nil); err != nil {
		return err
	}
	if _, err := v.copyTree(ctx, rep, before, name, nil); err != nil {
		return err
	}
	for _, e := range before.entries {
		now, err := before.root.Lstat(e.name)
		if err != nil || !os.SameFile(now, e.info) || now.Size() != e.info.Size() || !now.ModTime().Equal(e.info.ModTime()) {
			return errors.Join(fmt.Errorf("%s changed while it was copied", filepath.Join(b.Folder, e.name)), err)
		}
	}
	if err := d.common(ctx, b.Release); err != nil {
		return err
	}
	b.Record.fill(d.record)
	maps.Copy(d.record, map[string]any{"bundle": name, "bundle_image_sha256": work.SHA256(image), "bundle_bytes": bytesOf(before.entries),
		"finish": keys["sha256.FINISH.json"] != ""})
	d.ours = []string{"hao", name}
	return d.finish(ctx, rep)
}
