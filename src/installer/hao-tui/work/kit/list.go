// Package kit stages the files from which hao assembles an installation.
package kit

import (
	"context"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
)

// File is one entry in the installed kit's inventory.
type File = files.File

// Record writes a private kit's inventory as its last file.
func Record(ctx context.Context, rep *work.Report, dir string) error {
	return files.Record(ctx, rep, dir)
}

// RecordInstalled records the kit after adoption of the userspace row on its installer.
func RecordInstalled(ctx context.Context, rep *work.Report, dir, inPlace string) error {
	return files.RecordInstalled(ctx, rep, dir, inPlace)
}

// CheckKit returns the assembler's preflight on a recorded kit.
func CheckKit(dir string, owners bool) func(context.Context, *work.Report) error {
	return files.CheckKit(dir, owners)
}

// OthersCanChange checks ownership and write access along every path component.
func OthersCanChange(ctx context.Context, path string, owners bool) error {
	return files.OthersCanChange(ctx, path, owners)
}
