package opencore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"howett.net/plist"

	"github.com/lythka/hao/core/work"
)

type dict = map[string]any

func section(d dict, keys ...string) dict {
	for _, k := range keys {
		d, _ = d[k].(dict)
	}
	return d
}
func pyValue(v any) string {
	switch v := v.(type) {
	case []byte:
		return hex.EncodeToString(v)
	case bool:
		if v {
			return "True"
		}
		return "False"
	case nil:
		return "None"
	default:
		return fmt.Sprint(v)
	}
}
func elements(d dict) (map[string]bool, error) {
	set := map[string]bool{}
	for _, op := range []struct{ section, table, field, prefix string }{{"Kernel", "Add", "BundlePath", "kext:"}, {"Kernel", "Patch", "Comment", "kernel-patch:"}, {"Kernel", "Block", "Identifier", "kernel-block:"}, {"ACPI", "Add", "Path", "acpi:"}} {
		rows, _ := section(d, op.section)[op.table].([]any)
		for _, item := range rows {
			row, ok := item.(dict)
			if !ok {
				return nil, errors.New("invalid OpenCore entry")
			}
			if row["Enabled"] == true {
				name, ok := row[op.field].(string)
				if !ok {
					name = "?"
				}
				set[op.prefix+name] = true
			}
		}
	}
	for name := range section(d, "DeviceProperties", "Add") {
		set["device:"+name] = true
	}
	for _, s := range []string{"Kernel", "Booter", "UEFI"} {
		for k, v := range section(d, s, "Quirks") {
			key := strings.ToLower(s) + "-quirk:" + k
			switch n := v.(type) {
			case bool:
				if n {
					set[key] = true
				}
			case int64:
				if n > 0 {
					set[fmt.Sprintf("%s=%d", key, n)] = true
				}
			case uint64:
				if int64(n) > 0 {
					set[fmt.Sprintf("%s=%d", key, n)] = true
				}
			}
		}
	}
	for k, v := range section(d, "Misc", "Security") {
		if k != "PasswordHash" && k != "PasswordSalt" {
			set["security:"+k+"="+pyValue(v)] = true
		}
	}
	for guid, v := range section(d, "NVRAM", "Add") {
		keys, ok := v.(dict)
		if !ok {
			return nil, errors.New("invalid NVRAM Add")
		}
		for k, v := range keys {
			key := "nvram-add:" + guid + ":" + k
			if k == "csr-active-config" || k == "revblock" || k == "revpatch" {
				key += "=" + pyValue(v)
			}
			set[key] = true
		}
	}
	for guid, v := range section(d, "NVRAM", "Delete") {
		keys, ok := v.([]any)
		if !ok {
			return nil, errors.New("invalid NVRAM Delete")
		}
		for _, k := range keys {
			set["nvram-delete:"+guid+":"+pyValue(k)] = true
		}
	}
	set["nvram:WriteFlash="+pyValue(section(d, "NVRAM")["WriteFlash"])] = true
	return set, nil
}
func readCfg(esp *os.Root, name string) (dict, error) {
	b, err := esp.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var d dict
	_, err = plist.Unmarshal(b, &d)
	return d, err
}

type provenance struct {
	Kind, Source string
	Files        map[string]string
}
type overrides struct {
	Reasons map[string]string     `json:"opencore_reasons"`
	Kexts   map[string]provenance `json:"kext_provenance"`
	Generic bool                  `json:"opencore_generic"`
}

// Audit checks every configured choice and every enabled third-party kext against the recipe and target pins.
func Audit(ctx context.Context, esp, recipe *os.Root, target []byte) error {
	var model overrides
	if len(target) > 0 {
		if err := json.Unmarshal(target, &model); err != nil {
			return err
		}
	}
	read := func(p string, out any) error {
		b, err := recipe.ReadFile(p)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	reasons := map[string]string{}
	prov := map[string]provenance{}
	if err := read("config-reasons.json", &reasons); err != nil {
		return err
	}
	if err := read("kext-provenance.json", &prov); err != nil {
		return err
	}
	maps.Copy(reasons, model.Reasons)
	maps.Copy(prov, model.Kexts)
	for k, v := range reasons {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("empty reason for %s", k)
		}
	}
	cfg, err := readCfg(esp, Config)
	if err != nil {
		return err
	}
	choices, err := elements(cfg)
	if err != nil {
		return err
	}
	own := map[string]bool{}
	previous, err := readCfg(esp, "EFI/OC/config-yours.plist")
	if err == nil {
		own, err = elements(previous)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	generic := model.Generic && section(cfg, "PlatformInfo")["UpdateSMBIOSMode"] == "Create"
	bundles := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(choices)) {
		if own[key] {
			continue
		}
		reason, ok := reasons[key]
		if !ok || !generic && strings.HasPrefix(reason, "generic image only") {
			return fmt.Errorf("no applicable recorded reason for %s", key)
		}
		if b, ok := strings.CutPrefix(key, "kext:"); ok {
			top, _, _ := strings.Cut(b, "/Contents/")
			if !fs.ValidPath(top) {
				return fmt.Errorf("invalid kext path %s", top)
			}
			bundles[top] = true
		}
	}
	for _, b := range slices.Sorted(maps.Keys(bundles)) {
		pin, ok := prov[b]
		if !ok {
			return fmt.Errorf("%s has no source recorded", b)
		}
		if pin.Kind == "hao" {
			continue
		}
		dir := path.Join(kextDir, b)
		have := map[string]string{}
		err := fs.WalkDir(esp.FS(), dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			st, err := esp.Stat(p)
			if err != nil {
				return err
			}
			if !st.Mode().IsRegular() {
				return nil
			}
			f, err := esp.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			sum, err := work.HashAt(ctx, f, 0, st.Size(), nil)
			if err != nil {
				return err
			}
			have[strings.TrimPrefix(p, dir+"/")] = sum
			return nil
		})
		if err != nil {
			return err
		}
		if !maps.Equal(pin.Files, have) {
			var changed []string
			for k, want := range pin.Files {
				if have[k] != want {
					changed = append(changed, k)
				}
			}
			for k := range have {
				if _, ok := pin.Files[k]; !ok {
					changed = append(changed, k)
				}
			}
			slices.Sort(changed)
			return fmt.Errorf("%s differs from its recorded source %s (%s)", b, pin.Source, strings.Join(changed[:min(5, len(changed))], ", "))
		}
	}
	return nil
}

// DropAppleDouble removes the ._ AppleDouble files macOS creates on FAT32 volumes for
// extended attributes (such as com.apple.provenance on macOS 27 FSKit msdos mounts).
func DropAppleDouble(ctx context.Context, root *os.Root) error {
	_, err := dropAppleDouble(ctx, root)
	return err
}

func dropAppleDouble(ctx context.Context, root *os.Root) ([]string, error) {
	var junk []string
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cerr := context.Cause(ctx); cerr != nil {
			return cerr
		}
		if !d.IsDir() && strings.HasPrefix(path.Base(p), "._") {
			junk = append(junk, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, p := range junk {
		if err := root.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return junk, nil
}
