package probe

import (
	"strings"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/plist"
)

// GB is a decimal gigabyte, as drives are sold.
const GB = 1_000_000_000

var fakeDisks = map[string]map[string]any{
	"disk0": {"WholeDisk": true, "DeviceTreePath": "IODeviceTree:/disk0", "Internal": true, "VirtualOrPhysical": "Physical",
		"BusProtocol": "SATA", "TotalSize": int64(500 * GB), "MediaName": "APPLE SSD SM512E"},
	"disk1": {"WholeDisk": true, "Internal": true, "VirtualOrPhysical": "Virtual", "TotalSize": int64(499 * GB)},
	"disk3": {"WholeDisk": true, "Internal": false, "VirtualOrPhysical": "Virtual", "TotalSize": int64(100 * GB), "MediaName": "Disk Image"},
	"disk4": {"WholeDisk": true, "DeviceTreePath": "IODeviceTree:/disk4", "Internal": false, "VirtualOrPhysical": "Physical",
		"BusProtocol": "USB", "Removable": true, "TotalSize": int64(62 * GB), "MediaName": "SanDisk Ultra"},
	"disk6": {"WholeDisk": true, "DeviceTreePath": "IODeviceTree:/disk6", "Internal": false, "VirtualOrPhysical": "Physical",
		"BusProtocol": "USB", "Removable": true, "TotalSize": int64(16 * GB), "MediaName": "Small Stick"},
}

// FakeMac answers diskutil like test_installer.FakeMac, with the running system on disk1s5s1.
func FakeMac(listed ...string) *diskio.Fake {
	if len(listed) == 0 {
		listed = []string{"disk0", "disk1", "disk3", "disk4", "disk6"}
	}
	return &diskio.Fake{Answer: func(argv []string) ([]byte, bool) {
		j := strings.Join(argv, " ")
		switch {
		case j == "diskutil list -plist external physical":
			return plist.Encode(map[string]any{"WholeDisks": listed, "AllDisks": listed}), true
		case j == "diskutil info -plist /":
			return plist.Encode(map[string]any{"DeviceIdentifier": "disk1s5s1"}), true
		case strings.HasPrefix(j, "diskutil info -plist "):
			d, ok := fakeDisks[argv[3]]
			if !ok {
				return nil, false
			}
			m := map[string]any{"DeviceIdentifier": argv[3]}
			for k, v := range d {
				m[k] = v
			}
			return plist.Encode(m), true
		case j == "diskutil apfs list -plist":
			return plist.Encode(map[string]any{"Containers": []any{map[string]any{"ContainerReference": "disk1",
				"PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk0s2"}}}}}), true
		case strings.HasPrefix(j, "diskutil list -plist disk"):
			return plist.Encode(map[string]any{"AllDisksAndPartitions": []any{map[string]any{"Partitions": []any{
				map[string]any{"DeviceIdentifier": argv[3] + "s1", "DiskUUID": "UUID-" + argv[3]}}}}}), true
		}
		return nil, false
	}}
}
