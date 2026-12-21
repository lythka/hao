package opencore

import (
	"fmt"
	"slices"
	"strings"

	coreplist "github.com/lythka/hao/core/plist"
	"howett.net/plist"
)

const (
	nvAppleGUID         = "7C436110-AB2A-4BBB-A880-FE41995C9F82"
	nvMuxGUID           = "FA4CE28D-B62F-4C99-9CC3-6815686E30F9"
	dgpuPCIPath         = "PciRoot(0x0)/Pci(0x1,0x0)/Pci(0x0,0x0)"
	dgpuHDAPCIPath      = "PciRoot(0x0)/Pci(0x1,0x0)/Pci(0x0,0x1)"
	igpuPCIPath         = "PciRoot(0x0)/Pci(0x2,0x0)"
	igpuDemuxBlockerDir = "EFI/OC/Kexts/IGPUDemuxBlocker.kext"
)

const igpuDemuxBlockerPlistXML = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleDevelopmentRegion</key>
	<string>English</string>
	<key>CFBundleIdentifier</key>
	<string>org.hao.IGPUDemuxBlocker</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleName</key>
	<string>IGPUDemuxBlocker</string>
	<key>CFBundlePackageType</key>
	<string>KEXT</string>
	<key>CFBundleShortVersionString</key>
	<string>1.0.0</string>
	<key>CFBundleSignature</key>
	<string>????</string>
	<key>CFBundleVersion</key>
	<string>1.0.0</string>
	<key>IOKitPersonalities</key>
	<dict>
		<key>BlockAppleMuxControl</key>
		<dict>
			<key>CFBundleIdentifier</key>
			<string>com.apple.kpi.iokit</string>
			<key>IOClass</key>
			<string>IOService</string>
			<key>IOMatchCategory</key>
			<string>AppleMuxControl</string>
			<key>IONameMatch</key>
			<string>GMUX</string>
			<key>IOProbeScore</key>
			<integer>100000</integer>
			<key>IOProviderClass</key>
			<string>IOACPIPlatformDevice</string>
		</dict>
		<key>BlockBacklightACPI</key>
		<dict>
			<key>CFBundleIdentifier</key>
			<string>com.apple.kpi.iokit</string>
			<key>IOClass</key>
			<string>IOService</string>
			<key>IOMatchCategory</key>
			<string>IODisplayParameters</string>
			<key>IONameMatch</key>
			<string>backlight</string>
			<key>IOProbeScore</key>
			<integer>100000</integer>
			<key>IOProviderClass</key>
			<string>IOACPIPlatformDevice</string>
		</dict>
	</dict>
	<key>OSBundleRequired</key>
	<string>Root</string>
</dict>
</plist>
`

var igpuBootKCBlocks = []string{
	"com.apple.driver.AppleMuxControl",
	"com.apple.driver.AGDCBacklightControl",
	"com.apple.driver.AppleBacklight",
}

func disabledCardProps() map[string]any {
	return map[string]any{
		"IOName":     "Dortania Disabled Card",
		"class-code": []byte{0xFF, 0xFF, 0xFF, 0xFF},
		"device-id":  []byte{0xFF, 0xFF, 0x00, 0x00},
		"name":       "Dortania Disabled Card",
	}
}

// applyMBP82GPUMode configures exclusive igpu or dgpu NVRAM, DeviceProperties, kexts, and BootKC blocks in config.plist.
func applyMBP82GPUMode(rawCfg []byte, mode string) ([]byte, error) {
	if mode == "" {
		mode = "dgpu"
	}
	if mode != "igpu" && mode != "dgpu" {
		return nil, fmt.Errorf("unsupported MacBookPro8,2 GPU mode %q (expected dgpu or igpu)", mode)
	}
	var cfg map[string]any
	if _, err := plist.Unmarshal(rawCfg, &cfg); err != nil {
		return nil, err
	}
	ensureMap := func(parent map[string]any, key string) map[string]any {
		if m, ok := parent[key].(map[string]any); ok {
			return m
		}
		m := map[string]any{}
		parent[key] = m
		return m
	}
	if acpi, ok := cfg["ACPI"].(map[string]any); ok {
		if add, ok := acpi["Add"].([]any); ok {
			var kept []any
			for _, item := range add {
				if m, ok := item.(map[string]any); ok && m["Path"] == "SSDT-DGPU.aml" {
					continue
				}
				kept = append(kept, item)
			}
			acpi["Add"] = kept
		}
		if patches, ok := acpi["Patch"].([]any); ok {
			var kept []any
			for _, item := range patches {
				if m, ok := item.(map[string]any); ok && m["Comment"] == "_INI to XINI" {
					continue
				}
				kept = append(kept, item)
			}
			acpi["Patch"] = kept
		}
	}

	nvram := ensureMap(cfg, "NVRAM")
	nvAdd := ensureMap(nvram, "Add")
	nvDel := ensureMap(nvram, "Delete")
	muxAdd := ensureMap(nvAdd, nvMuxGUID)
	appAdd := ensureMap(nvAdd, nvAppleGUID)

	ensureDel := func(guid, key string) {
		var list []any
		if cur, ok := nvDel[guid].([]any); ok {
			list = cur
		}
		for _, item := range list {
			if item == key {
				nvDel[guid] = list
				return
			}
		}
		nvDel[guid] = append(list, key)
	}
	ensureDel(nvMuxGUID, "gpu-power-prefs")
	ensureDel(nvAppleGUID, "gpu-policy")

	curArgs, _ := appAdd["boot-args"].(string)
	fields := slices.DeleteFunc(strings.Fields(curArgs), func(s string) bool {
		return s == "-igpudemux"
	})
	if mode == "igpu" {
		fields = append(fields, "-igpudemux")
	}
	if curArgs != "" || len(fields) > 0 {
		appAdd["boot-args"] = strings.Join(fields, " ")
	}

	dp := ensureMap(cfg, "DeviceProperties")
	dpAdd := ensureMap(dp, "Add")
	dpDel := ensureMap(dp, "Delete")
	kernel := ensureMap(cfg, "Kernel")

	var kextAdd []any
	hadKextAdd := false
	if curAdd, ok := kernel["Add"].([]any); ok {
		hadKextAdd = true
		for _, item := range curAdd {
			if m, ok := item.(map[string]any); ok {
				bp, _ := m["BundlePath"].(string)
				if bp == "IGPUDemuxBlocker.kext" || bp == "AMDGPUWakeHandler.kext" {
					continue
				}
			}
			kextAdd = append(kextAdd, item)
		}
	}

	managed := map[string]bool{
		"com.apple.driver.AppleMuxControl":          true,
		"com.apple.driver.AGDCBacklightControl":     true,
		"com.apple.driver.AppleBacklight":           true,
		"com.apple.kext.AMDRadeonX3000":             true,
		"com.apple.driver.AppleIntelHD3000Graphics": true,
		"com.apple.driver.AppleIntelSNBGraphicsFB":  true,
	}
	var blocks []any
	if cur, ok := kernel["Block"].([]any); ok {
		for _, item := range cur {
			if m, ok := item.(map[string]any); ok {
				if id, _ := m["Identifier"].(string); managed[id] {
					continue
				}
			}
			blocks = append(blocks, item)
		}
	}

	if mode == "igpu" {
		muxAdd["gpu-power-prefs"] = []byte{0x01, 0x00, 0x00, 0x00}
		appAdd["gpu-policy"] = []byte{0x00}
		dpAdd[igpuPCIPath] = map[string]any{
			"AAPL00,DualLink":         []byte{0x01, 0x00, 0x00, 0x00},
			"AAPL00,IgnoreConnection": []byte{0x00, 0x00, 0x00, 0x00},
		}
		dpDel[igpuPCIPath] = []any{"AAPL,snb-platform-id", "AAPL00,IgnoreConnection", "AAPL00,DualLink"}
		dpAdd[dgpuPCIPath] = disabledCardProps()
		dpDel[dgpuPCIPath] = []any{"class-code", "device-id", "IOName", "name"}
		dpAdd[dgpuHDAPCIPath] = disabledCardProps()
		dpDel[dgpuHDAPCIPath] = []any{"class-code", "device-id", "IOName", "name"}
		kextAdd = append(kextAdd, map[string]any{
			"Arch":           "x86_64",
			"BundlePath":     "IGPUDemuxBlocker.kext",
			"Comment":        "Exclusive igpu mode: claim GMUX and ACPI backlight before AppleMuxControl/AppleBacklight",
			"Enabled":        true,
			"ExecutablePath": "",
			"MaxKernel":      "",
			"MinKernel":      "20.0.0",
			"PlistPath":      "Contents/Info.plist",
		})
		kernel["Add"] = kextAdd
		for _, bid := range igpuBootKCBlocks {
			blocks = append(blocks, map[string]any{
				"Arch":       "x86_64",
				"Comment":    "Exclusive igpu mode: disable " + bid + " in BootKC",
				"Enabled":    true,
				"Identifier": bid,
				"MaxKernel":  "",
				"MinKernel":  "20.0.0",
				"Strategy":   "Exclude",
			})
		}
	} else {
		muxAdd["gpu-power-prefs"] = []byte{0x00, 0x00, 0x00, 0x00}
		appAdd["gpu-policy"] = []byte{0x01}
		delete(dpAdd, dgpuPCIPath)
		delete(dpDel, dgpuPCIPath)
		delete(dpAdd, dgpuHDAPCIPath)
		delete(dpDel, dgpuHDAPCIPath)
		delete(dpAdd, igpuPCIPath)
		delete(dpDel, igpuPCIPath)
		if hadKextAdd {
			kernel["Add"] = kextAdd
		}
	}
	kernel["Block"] = blocks
	return coreplist.WritePlist(cfg, false)
}
