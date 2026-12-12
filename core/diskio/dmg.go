package diskio

import (
	"context"
	"os"

	"github.com/lythka/hao/core/work"
)

// CommandFunc runs an external macOS disk/image tool and returns stdout.
type CommandFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// MountFunc attaches image read-only at a private folder in workDir, invokes fn with the
// mounted root, and detaches it on exit (registering an undo hook on rep).
type MountFunc func(ctx context.Context, rep *work.Report, workDir, image string, fn func(*os.Root) error, options ...string) error

// DMG is the narrow disk-engine contract for attaching, mounting, creating, sealing, and
// enabling ownership on macOS disk images without producers invoking hdiutil/diskutil directly.
type DMG interface {
	Attach(ctx context.Context, image, mountDir string, writable bool) (detach func() error, err error)
	AttachReadOnly(ctx context.Context, image, mountDir string, extraArgs ...string) (detach func() error, err error)
	EnableOwnership(ctx context.Context, device string) error
	CreateCryptex(ctx context.Context, image string, size int64, like string) error
	SealCryptex(ctx context.Context, image string) (rootHashLine string, err error)
}
