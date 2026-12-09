package opencore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

const YoursConfig = "EFI/OC/config-yours.plist"

var userProtected = []string{
	"ACPI", "Booter", "DeviceProperties", "PlatformInfo", "UEFI",
	"Kernel.Block", "Kernel.Emulate", "Kernel.Force",
}

// MergeBack implements patches/opencore-user/src/merge_back.py in place on ESP: verifies every
// protected section still matches EFI/OC/config-yours.plist byte-for-byte, then merges the user's
// boot-args first (keeping hao's non-conflicting ones plus -crypt_force_avx) and NVRAM Delete keys.
func MergeBack(esp *os.Root) (string, error) {
	cfgBytes, err := esp.ReadFile(Config)
	if err != nil {
		return "", err
	}
	yoursBytes, err := esp.ReadFile(YoursConfig)
	if err != nil {
		return "", err
	}
	out, bootArgs, err := mergeUserConfig(cfgBytes, yoursBytes)
	if err != nil {
		return "", err
	}
	if err := writeRootFile(esp, Config, out); err != nil {
		return "", err
	}
	quoted, _ := json.Marshal(bootArgs)
	return fmt.Sprintf("opencore-user: boot-args %s", string(quoted)), nil
}

func mergeUserConfig(cfgBytes, yoursBytes []byte) ([]byte, string, error) {
	cv, _, err := patch.ReadPlist(cfgBytes)
	if err != nil {
		return nil, "", err
	}
	cfg, ok := cv.(*patch.PlistDict)
	if !ok {
		return nil, "", errors.New("opencore-user: config is not a dictionary")
	}
	yv, _, err := patch.ReadPlist(yoursBytes)
	if err != nil {
		return nil, "", err
	}
	yours, ok := yv.(*patch.PlistDict)
	if !ok {
		return nil, "", errors.New("opencore-user: config-yours is not a dictionary")
	}

	var changed []string
	for _, dotted := range userProtected {
		a, err := canonicalValue(getDotted(cfg, dotted))
		if err != nil {
			return nil, "", err
		}
		b, err := canonicalValue(getDotted(yours, dotted))
		if err != nil {
			return nil, "", err
		}
		if !bytes.Equal(a, b) {
			changed = append(changed, dotted)
		}
	}
	if len(changed) > 0 {
		return nil, "", fmt.Errorf("opencore-user: your OpenCore's %s changed: refused", strings.Join(changed, ", "))
	}

	nv, err := child(cfg, "NVRAM")
	if err != nil {
		return nil, "", err
	}
	add, err := child(nv, "Add")
	if err != nil {
		return nil, "", err
	}
	a, err := child(add, apple)
	if err != nil {
		return nil, "", err
	}
	theirs, _ := getDotted(yours, "NVRAM.Add."+apple+".boot-args").(string)
	ours, _ := a.Get("boot-args")
	oursStr, _ := ours.(string)
	merged := mergeBootArgs(theirs, strings.TrimSpace(oursStr+" "+forceAVXArg))
	a.Set("boot-args", merged)

	del, err := child(nv, "Delete")
	if err != nil {
		return nil, "", err
	}
	var delArr *patch.PlistArray
	if existing, ok := del.Get(apple); ok {
		if arr, ok := existing.(*patch.PlistArray); ok {
			delArr = arr
		}
	}
	if delArr == nil {
		delArr = new(patch.PlistArray)
		del.Set(apple, delArr)
	}
	if theirDel, ok := getDotted(yours, "NVRAM.Delete."+apple).(*patch.PlistArray); ok {
		for _, item := range theirDel.Items {
			if !slices.ContainsFunc(delArr.Items, func(x any) bool { return plistEqual(x, item) }) {
				delArr.Items = append(delArr.Items, item)
			}
		}
	}
	out, err := patch.WritePlist(cfg, false)
	if err != nil {
		return nil, "", err
	}
	return out, merged, nil
}

func getDotted(d *patch.PlistDict, dotted string) any {
	var cur any = d
	for part := range strings.SplitSeq(dotted, ".") {
		dict, ok := cur.(*patch.PlistDict)
		if !ok {
			return nil
		}
		v, exists := dict.Get(part)
		if !exists {
			return nil
		}
		cur = v
	}
	return cur
}

func canonicalValue(v any) ([]byte, error) {
	if v == nil {
		v = new(patch.PlistDict)
	}
	wrap := new(patch.PlistDict)
	wrap.Set("v", v)
	return patch.WritePlist(wrap, false)
}

func mergeBootArgs(theirs, ours string) string {
	tFields := strings.Fields(theirs)
	names := map[string]bool{}
	for _, tok := range tFields {
		name, _, _ := strings.Cut(tok, "=")
		names[name] = true
	}
	out := append([]string{}, tFields...)
	for _, tok := range strings.Fields(ours) {
		name, _, _ := strings.Cut(tok, "=")
		if !names[name] {
			out = append(out, tok)
		}
	}
	return strings.Join(out, " ")
}
