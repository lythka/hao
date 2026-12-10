// Package files records and verifies the contents and permissions of an installer kit.
package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"golang.org/x/sys/unix"
)

// OthersCanChange checks the ownership and permissions of each name on the
// way to path, including every symlink hop. owners is false only in Recovery,
// where the installer volume can ignore ownership and only root runs.
func OthersCanChange(ctx context.Context, path string, owners bool) error {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		path = cwd + "/" + path // Preserve .. after symlinks.
	}
	names, err := place.PathNames(path)
	if err != nil {
		return err
	}
	check := safety{owners: owners, checked: map[string]bool{}}
	for _, name := range append([]string{"/"}, names...) {
		if err := check.path(ctx, name, true); err != nil {
			return err
		}
	}
	return nil
}

type safety struct {
	owners    bool
	checked   map[string]bool
	devIgnore map[int32]bool
	batch     bool
	pending   []string
}

func (s *safety) path(ctx context.Context, path string, ancestor bool) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if s.checked[path] {
		return nil
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		if errors.Is(err, unix.ENOENT) && ancestor {
			return nil
		}
		return err
	}
	uid := int(st.Uid)
	if s.owners {
		sudo, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
		if uid != 0 && uid != 99 && uid != os.Geteuid() && !(os.Geteuid() == 0 && err == nil && sudo == uint64(uid)) {
			return fmt.Errorf("%s belongs to another user", path)
		}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil
	}
	if s.owners {
		ignore, ok := s.devIgnore[st.Dev]
		if !ok {
			var mount unix.Statfs_t
			if err := unix.Statfs(path, &mount); err != nil {
				return err
			}
			ignore = mount.Flags&unix.MNT_IGNORE_OWNERSHIP != 0
			if s.devIgnore == nil {
				s.devIgnore = map[int32]bool{}
			}
			s.devIgnore[st.Dev] = ignore
		}
		if ignore {
			return fmt.Errorf("%s is on a volume that ignores ownership", path)
		}
	}
	sticky := ancestor && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&unix.S_ISVTX != 0
	if !sticky && (st.Mode&2 != 0 || st.Mode&020 != 0 && st.Gid != 80) {
		return fmt.Errorf("%s can be written by others", path)
	}
	if s.batch {
		s.pending = append(s.pending, path)
		if len(s.pending) >= 512 {
			if err := s.flush(ctx); err != nil {
				return err
			}
		}
	} else if err := acl(ctx, []string{path}); err != nil {
		return err
	}
	s.checked[path] = true
	return nil
}

func (s *safety) flush(ctx context.Context) error {
	if len(s.pending) == 0 {
		return nil
	}
	err := acl(ctx, s.pending)
	s.pending = s.pending[:0]
	return err
}

// ls -b escapes newlines in names. Its extended ACL entries have an indexed
// first field, so a filename cannot be mistaken for an access rule.
func acl(ctx context.Context, names []string) error {
	cmd := exec.CommandContext(ctx, "/bin/ls", append([]string{"-ldebn"}, names...)...)
	cmd.Env = []string{"LC_ALL=C"}
	b, err := cmd.Output()
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(line)
		at := slices.Index(f, "allow")
		if at < 0 || len(f) == 0 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		for _, right := range strings.FieldsFunc(strings.Join(f[at+1:], ","), func(r rune) bool { return r == ',' }) {
			switch right {
			case "write", "append", "add_file", "add_subdirectory", "delete_child", "delete", "writeattr", "writeextattr", "writesecurity", "chown":
				return fmt.Errorf("an access list allows changes in %s: %s", names[0], line)
			}
		}
	}
	return nil
}
