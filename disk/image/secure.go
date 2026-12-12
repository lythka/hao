package image

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lythka/hao/core/work"
)

// openDirNoFollow opens rel inside data without traversing any symlink component.
func openDirNoFollow(data *os.Root, rel string) (*os.File, error) {
	parts := strings.Split(rel, "/")
	cur := ""
	for _, p := range parts {
		if cur == "" {
			cur = p
		} else {
			cur += "/" + p
		}
		info, err := data.Lstat(cur)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", cur)
		}
	}
	f, err := data.Open(rel)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.IsDir() {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s is not a directory", rel)
	}
	return f, nil
}

var secureRequired = []string{"usr", "usr/local", "usr/local/bin"}
var secureLegacyRequired = []string{"usr/local/lib", "usr/local/lib/hao"}

// SecureDataFolders verifies the target Data volume's usr/local/bin hierarchy
// and, when running as root, removes inherited ACLs and group/other write bits.
// Disk exclusively owns mounted volume ACL and permission hardening.
func SecureDataFolders(ctx context.Context, rep *work.Report, data *os.Root) error {
	return secureDataFolders(ctx, rep, data, os.Geteuid() == 0, 0)
}

func secureDataFolders(ctx context.Context, rep *work.Report, data *os.Root, privileged bool, owner uint32) error {
	checkList := append([]string(nil), secureRequired...)
	hasLegacyLib := false
	if _, serr := os.Lstat(filepath.Join(data.Name(), "usr/local/lib/hao")); serr == nil {
		checkList = append(checkList, secureLegacyRequired...)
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
		dir, err := openDirNoFollow(data, name)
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
		if err := dir.Chmod(st.Mode() &^ 0o022); err != nil {
			return err
		}
		if rep != nil {
			rep.Item(checkList[i])
		}
	}
	if hasLegacyLib {
		lib := filepath.Join(data.Name(), "usr/local/lib/hao")
		if msg, err := exec.CommandContext(ctx, "/bin/chmod", "-RP", "-N", lib).CombinedOutput(); err != nil {
			return fmt.Errorf("removing inherited ACLs from hao: %w: %s", err, msg)
		}
	}
	return nil
}
