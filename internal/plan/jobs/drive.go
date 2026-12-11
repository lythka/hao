package jobs

import "github.com/lythka/hao/internal/core/diskio"

// Target is the drive the person chose and confirmed by typing its name, as it was at that moment.
type Target = diskio.Target

// Volume is one mounted volume of the installer drive.
type Volume = diskio.Volume

// Volumes are the installer drive's three: OpenCore, the Recovery, and hao with the installation files.
type Volumes = diskio.Volumes

// RecoveryRequest is the installer's Recovery to prepare: a private copy of BaseSystem with OVERLAYS installed.
type RecoveryRequest = diskio.RecoveryRequest

// AssembleRequest asks the root helper to assemble a staged kit into an image file LOCAL/target.img.
type AssembleRequest = diskio.AssembleRequest

// Assembler is implemented by a Privileged helper that can assemble an image file as root.
type Assembler = diskio.Assembler

// Privileged is everything hao does as root on the Mac that makes the installer, and nothing else.
type Privileged = diskio.Privileged
