// Package diskio defines thin stdlib-only protocol types and interfaces shared
// between the disk engine (internal/disk/*) and plan orchestration (internal/plan/*).
package diskio

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/lythka/hao/internal/core/work"
)

// Host runs outside commands. Run returns stdout; a non-zero exit is an error that carries stderr.
type Host interface {
	Run(ctx context.Context, argv ...string) ([]byte, error)
}

// System runs commands on this Mac.
type System struct{}

// Run implements Host.
func (System) Run(ctx context.Context, argv ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), &CommandError{Argv: argv, Stderr: strings.TrimSpace(errb.String()), Err: err}
	}
	return out.Bytes(), nil
}

// CommandError is a command that did not succeed.
type CommandError struct {
	Argv   []string
	Stderr string
	Err    error
}

func (e *CommandError) Error() string {
	msg := strings.Join(e.Argv, " ") + ": " + e.Err.Error()
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

func (e *CommandError) Unwrap() error { return e.Err }

// Fake answers commands from a function; an unanswered command fails, so a test sees every command it causes.
type Fake struct {
	Answer func(argv []string) ([]byte, bool)
	Ran    [][]string
}

// Run implements Host.
func (f *Fake) Run(_ context.Context, argv ...string) ([]byte, error) {
	f.Ran = append(f.Ran, append([]string(nil), argv...))
	if f.Answer != nil {
		if out, ok := f.Answer(argv); ok {
			return out, nil
		}
	}
	return nil, &CommandError{Argv: argv, Err: fmt.Errorf("not answered by the fake")}
}

// Policy is which side of the machine a command writes to.
type Policy string

const (
	External Policy = "external" // create-installer and build-disk: an external physical whole disk
	Internal Policy = "internal" // install: this Mac's own disk, from the installer's Recovery
)

// Drive is one whole disk as the questions show it.
type Drive struct {
	ID      string // disk4
	Media   string // SanDisk Ultra
	Bytes   int64
	Refusal string // why it may not be erased; empty when it may
	Own     bool   // one of this Mac's own disks (internal and fixed, or holding the running system)
}

// Label is "disk4  SanDisk Ultra 62.0 GB", the confirmation line's name for the drive.
func (d Drive) Label() string {
	return fmt.Sprintf("%s  %s %.1f GB", d.ID, d.Media, float64(d.Bytes)/1e9)
}

// Identity is what says a drive is the one the user confirmed and not another that took its number.
type Identity struct {
	Media, Bus, Path string
	Size             int64
	Partitions       []string
}

// Target is the drive the person chose and confirmed by typing its name, as it was at that moment.
// It is checked again just before it is erased, by the app and by the root helper.
type Target struct {
	Disk    string // "disk4"
	Expect  Identity
	Policy  Policy
	Minimum int64
	Sources []string // paths hao reads from: a drive that holds one is refused
	// Image is the file behind Disk when the installer goes into an image file instead of a drive.
	Image string
}

// Volume is one mounted volume of the installer drive. UUID is how it is known again.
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

// RecoveryRequest is the installer's Recovery to prepare: a private copy of BaseSystem with Overlays installed.
type RecoveryRequest struct {
	BaseSystem string
	Overlays   []string
	Out        string // a new file of this user's
}

// AssembleRequest asks the root helper to assemble a staged kit into an image file LocalDir/target.img.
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

// Privileged is everything hao does as root on the Mac that makes the installer, and nothing else.
type Privileged interface {
	Erase(ctx context.Context, target Target, bootMB int) (Volumes, error)
	Recovery(ctx context.Context, req RecoveryRequest, rep *work.Report) error
	Eject(ctx context.Context, target Target) error
	Close() error
}

// Session is the narrow running-job context needed by disk helpers (implemented by *jobs.Run).
type Session interface {
	Context() context.Context
	Log(level work.Level, text string)
	Undo(what string, fn func(context.Context) error)
	Password(ctx context.Context, why, wrong string) ([]byte, error)
	Accepted()
}
