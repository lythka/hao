package assemble

import (
	"slices"
	"strings"
	"testing"
)

// macOS 27+ (Darwin 26+) mounts FAT through FSKit and uses diskutil image attach / diskutil eject directly without
// trying and falling back; Tahoe (Darwin 25) uses /sbin/mount_msdos and hdiutil directly.
func TestOSVersionDispatchForFATAndDiskImages(t *testing.T) {
	// macOS 27 (Darwin 27): FSKit FAT mount, diskutil image attach, diskutil eject; zero mount_msdos or hdiutil detach
	b27, w27 := firstLayers(t)
	b27.darwin = 27
	must(t, began(t, b27))
	calls27 := joined(w27.calls)
	wk27 := b27.Config.Work
	for _, want := range []string{
		"diskutil image attach --readOnly --nobrowse --mountOptions owners --mountPoint " + wk27 + "/filesystem /staged/golden-payload/filesystem.dmg",
		"diskutil eject /dev/disk80",
		"diskutil mount -mountOptions nobrowse -mountPoint " + wk27 + "/mnt/esp /dev/disk70s1",
		"diskutil eject /dev/disk70",
	} {
		if !slices.Contains(calls27, want) {
			t.Fatalf("Darwin 27 missing %q:\n%s", want, strings.Join(calls27, "\n"))
		}
	}
	for _, bad := range []string{"/sbin/mount_msdos", "hdiutil attach -readonly", "hdiutil detach"} {
		if index(calls27, bad) >= 0 {
			t.Fatalf("Darwin 27 must not call %q:\n%s", bad, strings.Join(calls27, "\n"))
		}
	}

	// macOS 26 Tahoe (Darwin 25): /sbin/mount_msdos directly with no FSKit fallback; hdiutil attach/detach
	b25, w25 := firstLayers(t)
	b25.darwin = 25
	w25.fail = func(a []string) bool { return a[0] == "/sbin/mount_msdos" }
	if err := began(t, b25); err == nil || !strings.Contains(err.Error(), "mount_msdos") {
		t.Fatalf("Darwin 25 should fail directly when mount_msdos fails: %v", err)
	}
	if index(joined(w25.calls), "diskutil mount -mountOptions nobrowse -mountPoint "+b25.Config.Work+"/mnt/esp") >= 0 {
		t.Fatal("Darwin 25 must not fall back to FSKit mount")
	}

	if parseDarwinMajor("27.2.0") != 27 || parseDarwinMajor("25.6.0") != 25 || parseDarwinMajor("") != 0 {
		t.Fatal("parseDarwinMajor")
	}
}
