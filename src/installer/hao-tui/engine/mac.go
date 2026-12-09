package engine

import (
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// ThisMac is what the header says about the Mac hao runs on.
type ThisMac struct {
	MacOS     string // 27.2
	Intel     bool
	FreeBytes int64
}

// Line is "macOS 27.2 · Apple silicon · 812 GB free".
func (m ThisMac) Line() string {
	arch := "Apple silicon"
	if m.Intel {
		arch = "Intel"
	}
	return fmt.Sprintf("macOS %s · %s · %d GB free", m.MacOS, arch, m.FreeBytes/1_000_000_000)
}

// ReadThisMac asks sw_vers and uname, and the file system holding HOME for its free space.
func ReadThisMac(ctx context.Context, h Host, home string) ThisMac {
	var m ThisMac
	if out, err := h.Run(ctx, "sw_vers", "-productVersion"); err == nil {
		m.MacOS = strings.TrimSpace(string(out))
	}
	if out, err := h.Run(ctx, "uname", "-m"); err == nil {
		m.Intel = strings.TrimSpace(string(out)) == "x86_64"
	}
	var st syscall.Statfs_t
	if home != "" && syscall.Statfs(home, &st) == nil {
		m.FreeBytes = int64(st.Bavail) * int64(st.Bsize)
	}
	return m
}

// Tilde writes a path under the home folder as ~/...
func Tilde(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
