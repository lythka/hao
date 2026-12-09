package assemble

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"howett.net/plist"
)

// Only root in the installer's booted Recovery can accept a volume that
// ignores ownership. Mode, ACL, link and content checks still apply.
func installerRecovery(dir, stick string, uid int, recovery func() bool) bool {
	if uid != 0 || !filepath.IsAbs(stick) {
		return false
	}
	actual, err := os.Stat(dir)
	if err != nil {
		return false
	}
	carried, err := os.Stat(filepath.Join(stick, "kit"))
	return err == nil && os.SameFile(actual, carried) && recovery()
}

func kitOwners(dir string) bool {
	return !installerRecovery(dir, os.Getenv("HAO_STICK"), os.Geteuid(), bootedRecovery)
}

func bootedRecovery() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "-plist", "/").Output()
	if err != nil {
		return false
	}
	var root map[string]any
	_, err = plist.Unmarshal(b, &root)
	writable, ok := root["WritableVolume"].(bool)
	return err == nil && ok && !writable && root["VolumeName"] == "macOS Base System"
}
