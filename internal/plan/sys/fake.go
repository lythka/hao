package engine

import (
	"strings"

	"github.com/lythka/hao/internal/disk/probe"
)

// GB is a decimal gigabyte, as drives are sold.
const GB = probe.GB

// FakeMac answers diskutil like test_installer.FakeMac, with the running system on disk1s5s1. Tests and the
// --demo screen use it; it touches nothing.
func FakeMac(listed ...string) *Fake { return probe.FakeMac(listed...) }

// DemoMac is FakeMac that also answers what the demo's checks ask: macOS 27.2 on Apple silicon.
func DemoMac() *Fake {
	f := FakeMac()
	disks := f.Answer
	f.Answer = func(argv []string) ([]byte, bool) {
		switch strings.Join(argv, " ") {
		case "sw_vers -productVersion":
			return []byte("27.2\n"), true
		case "uname -m":
			return []byte("arm64\n"), true
		case "networksetup -listallhardwareports":
			return []byte("Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: Thunderbolt Ethernet Slot 1\nDevice: en7\n"), true
		case "ifconfig en7":
			return []byte("en7: flags=8863<UP,RUNNING>\n\tmedia: autoselect (1000baseT <full-duplex>)\n\tstatus: active\n"), true
		}
		return disks(argv)
	}
	return f
}
