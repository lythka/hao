package apple27

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"github.com/lythka/hao/core/diskio"
	"github.com/lythka/hao/core/work"
)

// What the part made from macOS Tahoe (work/tahoe) uses of this package.

// defaultMount is wired by internal/register to disk/dmg.Mounted so disk
// exclusively owns hdiutil/diskutil image mounting.
var defaultMount diskio.MountFunc

// SetMounter registers the disk-layer read-only image mounter used by apple27.
func SetMounter(fn diskio.MountFunc) {
	defaultMount = fn
}

// Tool is the pinned ipsw program.
type Tool = tool

// OpenTool unpacks the ipsw program from its release ARCHIVE, which must be PIN, into a new folder in DIR that is also its
// home. Removing DIR removes it.
func OpenTool(ctx context.Context, archive string, pin Pin, dir string) (*Tool, error) {
	return openTool(ctx, Config{Tool: archive, ToolPin: pin, Work: dir, runs: system})
}

// Command is the tool with ARGS. It runs in a folder of its own: paths are whole.
func (t *tool) Command(ctx context.Context, args ...string) *exec.Cmd { return t.command(ctx, args...) }

// Command is a program in its own process group, killed with its children when CTX ends.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return command(ctx, name, args...)
}

// Mounted attaches IMAGE read-only at a new folder in DIR, gives its files to FN and detaches it, however FN ends. OPTIONS
// are extra mount flags forwarded to the disk layer.
func Mounted(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error {
	if defaultMount == nil {
		return errors.New("apple27: disk mounter not configured (wire disk/dmg via SetMounter)")
	}
	return defaultMount(ctx, rep, dir, image, fn, options...)
}

// Failed is a failure while making a part, in a person's words.
func Failed(what string, err error) error { return failed(what, err) }
