package assemble

import (
	"strings"
	"testing"
)

// macOS 27 refuses msdosfs.kext's signature, so mount_msdos cannot mount the EFI partition: it is mounted through FSKit
// (diskutil mount), at the same place, and the build goes on.
func TestTheESPMountsThroughFSKitWithoutMsdosfs(t *testing.T) {
	b, w := firstLayers(t)
	w.fail = func(a []string) bool { return a[0] == "/sbin/mount_msdos" }
	must(t, began(t, b))
	calls := joined(w.calls)
	wk := b.Config.Work
	at := index(calls, "/sbin/mount_msdos -o nobrowse /dev/disk70s1 "+wk+"/mnt/esp")
	if at < 0 || at+1 >= len(calls) || calls[at+1] != "diskutil mount -mountOptions nobrowse -mountPoint "+wk+"/mnt/esp /dev/disk70s1" {
		t.Fatalf("the FSKit mount does not follow the failed direct one:\n%s", strings.Join(calls, "\n"))
	}
	// both failing stops the build with both reasons
	b2, w2 := firstLayers(t)
	w2.fail = func(a []string) bool { return a[0] == "/sbin/mount_msdos" || strings.Contains(strings.Join(a, " "), "/mnt/esp /dev/") }
	if err := began(t, b2); err == nil || !strings.Contains(err.Error(), "mount_msdos") {
		t.Fatalf("both mounts failing: %v", err)
	}
}
