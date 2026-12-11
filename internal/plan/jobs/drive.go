package jobs

import (
	"context"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/sys"
)

// Target is the drive the person chose and confirmed by typing its name, as it was at that moment. It is checked again
// just before it is erased, by the app and by the root helper: a drive that took its number is never erased.
type Target struct {
	Disk    string // "disk4"
	Expect  engine.Identity
	Policy  engine.Policy
	Minimum int64
	Sources []string // paths hao reads from: a drive that holds one is refused
	// Image is the file behind Disk when the installer goes into an image file instead of a drive. This user attached it,
	// so nothing about it needs root.
	Image string
}

// Volume is one mounted volume of the installer drive. UUID is how it is known again: a mount point can be taken by
// another drive.
type Volume struct {
	Device string // "disk4s2"
	Mount  string
	UUID   string
}

// Volumes are the installer drive's three: OpenCore, the Recovery, and hao with the installation files.
type Volumes struct {
	EFI  Volume
	Boot Volume // HAOBOOT, FAT32
	Kit  Volume // HAO, Mac OS Extended
}

// RecoveryRequest is the installer's Recovery to prepare: a private copy of BaseSystem with OVERLAYS installed.
type RecoveryRequest struct {
	BaseSystem string
	Overlays   []string
	Out        string // a new file of this user's
}

// AssembleRequest asks the root helper to assemble a staged kit into an image file LOCAL/target.img.
type AssembleRequest struct {
	KitDir       string
	LocalDir     string
	VolGroup     string
	Finish       []string
	BaseCacheDir string
}

// Assembler is implemented by a Privileged helper that can assemble an image file as root.
type Assembler interface {
	Assemble(ctx context.Context, req AssembleRequest, rep *work.Report) error
}

// Privileged is everything hao does as root on the Mac that makes the installer, and nothing else: no shell string, no
// path the helper has not checked itself. The root helper (work/root) implements it; tests use a fake.
type Privileged interface {
	// Erase checks TARGET again, erases it and lays out and mounts the installer's volumes, writable by this user.
	Erase(ctx context.Context, target Target, bootMB int) (Volumes, error)
	// Recovery prepares the installer's Recovery.
	Recovery(ctx context.Context, req RecoveryRequest, rep *work.Report) error
	// Eject unmounts TARGET after the last write, so it can be pulled out.
	Eject(ctx context.Context, target Target) error
	// Close ends the helper. It also ends by itself when the app goes away.
	Close() error
}
