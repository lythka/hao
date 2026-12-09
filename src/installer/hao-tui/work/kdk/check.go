package kdk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"golang.org/x/sys/unix"
	"howett.net/plist"
)

var kitImageName = regexp.MustCompile(`^Kernel_Debug_Kit_([\d.]+)_build_(\w+)\.dmg$`)
var aclEntry = regexp.MustCompile(`(?m)^\s*[0-9]+: `)

// CheckExpanded checks the supplied expanded kit in place before Recovery
// consumes it. The donor image name fixes its product version and build.
func CheckExpanded(ctx context.Context, dir, image string) error {
	want := kitImageName.FindStringSubmatch(filepath.Base(image))
	if len(want) != 3 || !filepath.IsAbs(dir) {
		return errors.New("invalid Kernel Debug Kit image or folder name")
	}
	if err := place.Owned(dir, os.Geteuid()); err != nil {
		return err
	}
	acl, err := apple27.Command(ctx, "/bin/ls", "-ldeb", dir).Output()
	if err != nil {
		return err
	}
	if aclEntry.Match(acl) {
		return errors.New("the Kernel Debug Kit folder has access control entries")
	}
	var mount unix.Statfs_t
	if err := unix.Statfs(dir, &mount); err != nil {
		return err
	}
	mine := []int{0, os.Geteuid()}
	if uid, err := strconv.Atoi(os.Getenv("SUDO_UID")); err == nil && os.Geteuid() == 0 {
		mine = append(mine, uid)
	}
	if mount.Flags&unix.MNT_IGNORE_OWNERSHIP != 0 {
		mine = append(mine, 99)
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		mode := st.Mode()
		if !slices.Contains(mine, int(st.Sys().(*syscall.Stat_t).Uid)) {
			return fmt.Errorf("another user owns %s", path)
		}
		if mode&os.ModeSymlink != 0 && path != dir {
			return nil
		}
		if !(mode.IsRegular() || mode.IsDir()) || mode.Perm()&022 != 0 {
			return fmt.Errorf("unsafe Kernel Debug Kit entry %s", path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, path := range []string{"System", "System/Library", "System/Library/CoreServices", Extensions} {
		st, err := os.Lstat(filepath.Join(dir, path))
		if err != nil || !st.IsDir() {
			return fmt.Errorf("missing Kernel Debug Kit directory %s", path)
		}
	}
	if err := layout(dir, false); err != nil {
		return err
	}
	var version struct{ ProductVersion, ProductBuildVersion string }
	b, err := os.ReadFile(filepath.Join(dir, SystemVersion))
	if err != nil {
		return err
	}
	if _, err := plist.Unmarshal(b, &version); err != nil {
		return err
	}
	if version.ProductVersion != want[1] || version.ProductBuildVersion != want[2] {
		return fmt.Errorf("Kernel Debug Kit version %s (%s), expected %s (%s)", version.ProductVersion, version.ProductBuildVersion, want[1], want[2])
	}
	return nil
}
