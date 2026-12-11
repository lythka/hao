package diskio

import "context"

// CommandFunc runs an external macOS disk/image tool and returns stdout.
type CommandFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// DMG is the narrow disk-engine contract for attaching, mounting, sealing, and
// enabling ownership on macOS disk images without producers invoking hdiutil/diskutil directly.
type DMG interface {
	Attach(ctx context.Context, image, mountDir string, writable bool) (detach func() error, err error)
	AttachReadOnly(ctx context.Context, image, mountDir string, extraArgs ...string) (detach func() error, err error)
	EnableOwnership(ctx context.Context, device string) error
	SealCryptex(ctx context.Context, image string) (rootHashLine string, err error)
}
