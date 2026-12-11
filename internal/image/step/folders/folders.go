// Package folders applies the target-side folder checks for the hao command.
package folders

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/core/vol"
)

var required = []string{"usr", "usr/local", "usr/local/bin"}
var legacyRequired = []string{"usr/local/lib", "usr/local/lib/hao"}

// Secure verifies the target's own usr hierarchy and, when root, removes
// inherited ACLs and write permissions granted to group or other users.
func Secure(ctx context.Context, rep *work.Report, data *os.Root) error {
	return secure(ctx, rep, data, os.Geteuid() == 0, 0)
}

func secure(ctx context.Context, rep *work.Report, data *os.Root, privileged bool, owner uint32) error {
	top, err := vol.Top(data)
	if err != nil {
		return err
	}
	defer top.Close()
	checkList := append([]string(nil), required...)
	hasLegacyLib := false
	if _, serr := os.Lstat(filepath.Join(data.Name(), "usr/local/lib/hao")); serr == nil {
		checkList = append(checkList, legacyRequired...)
		hasLegacyLib = true
	}
	var dirs []*os.File
	defer func() {
		for _, d := range dirs {
			d.Close()
		}
	}()
	for _, name := range checkList {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		dir, err := vol.Enter(top, name)
		if err != nil {
			return fmt.Errorf("hao-command: %s is not a folder: %w", name, err)
		}
		dirs = append(dirs, dir)
	}
	if !privileged {
		return nil
	}
	for i, dir := range dirs {
		st, err := dir.Stat()
		if err != nil {
			return err
		}
		if st.Sys().(*syscall.Stat_t).Uid != owner {
			return fmt.Errorf("hao-command: %s is not root’s folder", checkList[i])
		}
		cmd := exec.CommandContext(ctx, "/bin/chmod", "-N", "/dev/fd/3")
		cmd.ExtraFiles = []*os.File{dir}
		if msg, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("removing the ACL on %s: %w: %s", checkList[i], err, msg)
		}
		if err := dir.Chmod(st.Mode() &^ 0022); err != nil {
			return err
		}
		if rep != nil {
			rep.Item(checkList[i])
		}
	}
	// Every ancestor is now root-owned, excludes other writers and has no
	// extended ACL. Physical traversal keeps links out of the recursion.
	if hasLegacyLib {
		lib := filepath.Join(data.Name(), "usr/local/lib/hao")
		if msg, err := exec.CommandContext(ctx, "/bin/chmod", "-RP", "-N", lib).CombinedOutput(); err != nil {
			return fmt.Errorf("removing inherited ACLs from hao: %w: %s", err, msg)
		}
	}
	return nil
}
