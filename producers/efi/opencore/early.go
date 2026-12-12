package opencore

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	coreplist "github.com/lythka/hao/core/plist"
	"howett.net/plist"
)

const kextDir = "EFI/OC/Kexts"

type bundle struct {
	info, root, id, exe string
	deps                []string
}

func info(r *os.Root, dir string) (bundle, error) {
	b := bundle{root: dir}
	var data []byte
	var err error
	for _, p := range []string{"Contents/Info.plist", "Info.plist"} {
		b.info = p
		data, err = r.ReadFile(path.Join(dir, p))
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	if err != nil {
		return b, err
	}
	var v struct {
		ID   string         `plist:"CFBundleIdentifier"`
		Exe  string         `plist:"CFBundleExecutable"`
		Deps map[string]any `plist:"OSBundleLibraries"`
	}
	if _, err = plist.Unmarshal(data, &v); err != nil {
		return b, err
	}
	if v.ID == "" {
		return b, fmt.Errorf("no bundle identifier in %s", dir)
	}
	b.id, b.exe, b.deps = v.ID, v.Exe, slices.Sorted(maps.Keys(v.Deps))
	return b, nil
}

// copyBundle follows only symlinks inside the donor root. FAT stores the resulting files.
func copyBundle(sys, esp *os.Root, src, dst string, depth int) error {
	if depth > 128 {
		return errors.New("cyclic or excessively deep kext tree")
	}
	st, err := sys.Stat(src)
	if err != nil {
		return err
	}
	if st.IsDir() {
		if err = esp.MkdirAll(dst, 0755); err != nil {
			return err
		}
		entries, err := fs.ReadDir(sys.FS(), src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err = copyBundle(sys, esp, path.Join(src, entry.Name()), path.Join(dst, entry.Name()), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("unsupported kext member %s", src)
	}
	f, err := sys.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := esp.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return errors.Join(err, out.Close())
}

// EarlyKexts supplies only the early drivers absent from the linked collections and enabled EFI bundles.
func EarlyKexts(sys, esp *os.Root, roots []byte) error {
	_, err := earlyKextsTo(sys, esp, esp, roots)
	return err
}

func earlyKextsTo(sys, espIn, stageOut *os.Root, roots []byte) ([]string, error) {
	b, err := espIn.ReadFile(Config)
	if err != nil {
		return nil, err
	}
	var cfg map[string]any
	if _, err = plist.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	k, ok := cfg["Kernel"].(map[string]any)
	if !ok {
		return nil, errors.New("config lacks Kernel")
	}
	add, ok := k["Add"].([]any)
	if !ok {
		return nil, errors.New("config lacks Kernel.Add")
	}
	have := map[string]bool{}
	for _, n := range []string{"BootKernelExtensions.kc", "SystemKernelExtensions.kc"} {
		f, err := sys.Open("System/Library/KernelCollections/" + n)
		if err != nil {
			return nil, err
		}
		ids, err := kcMembers(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			have[id] = true
		}
	}
	for _, entry := range add {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, errors.New("invalid Kernel.Add entry")
		}
		if m["Enabled"] != true {
			continue
		}
		p, ok := m["BundlePath"].(string)
		if !ok || !fs.ValidPath(p) {
			return nil, errors.New("invalid enabled bundle path")
		}
		bi, err := info(espIn, path.Join(kextDir, p))
		if err != nil {
			return nil, err
		}
		have[bi.id] = true
	}
	var need []string
	for line := range strings.SplitSeq(string(roots), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !have[line] {
			need = append(need, line)
		}
	}
	var installed []string
	if len(need) > 0 {
		index := map[string]bundle{}
		err := fs.WalkDir(sys.FS(), "System/Library/Extensions", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Name() != "Info.plist" {
				return nil
			}
			dir := path.Dir(p)
			if path.Base(dir) == "Contents" {
				dir = path.Dir(dir)
			}
			if !strings.HasSuffix(dir, ".kext") {
				return nil
			}
			bi, err := info(sys, dir)
			if err == nil {
				index[bi.id] = bi
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		var ordered []bundle
		visiting := map[string]bool{}
		var visit func(string) error
		visit = func(id string) error {
			if have[id] || strings.HasPrefix(id, "com.apple.kpi.") {
				return nil
			}
			bi, ok := index[id]
			if !ok {
				return fmt.Errorf("missing kext dependency %s", id)
			}
			if visiting[id] {
				return fmt.Errorf("cyclic kext dependency %s", id)
			}
			visiting[id] = true
			for _, dep := range bi.deps {
				if err := visit(dep); err != nil {
					return err
				}
			}
			delete(visiting, id)
			have[id] = true
			ordered = append(ordered, bi)
			return nil
		}
		for _, id := range need {
			if err := visit(id); err != nil {
				return nil, err
			}
		}
		for _, bi := range ordered {
			if bi.exe == "" || path.Base(bi.exe) != bi.exe {
				return nil, fmt.Errorf("invalid executable in %s", bi.root)
			}
			exe := bi.exe
			if path.Dir(bi.info) == "Contents" {
				exe = path.Join("Contents/MacOS", exe)
			}
			if st, err := sys.Stat(path.Join(bi.root, exe)); err != nil || !st.Mode().IsRegular() {
				return nil, fmt.Errorf("missing executable in %s", bi.root)
			}
			name := path.Base(bi.root)
			dest := path.Join(kextDir, name)
			if err = copyBundle(sys, stageOut, bi.root, dest, 0); err != nil {
				return nil, err
			}
			installed = append(installed, dest)
			add = append(add, map[string]any{"Arch": "x86_64", "BundlePath": name, "Comment": "Early Tahoe display/network: " + bi.id, "Enabled": true, "ExecutablePath": exe, "PlistPath": bi.info, "MinKernel": "27.0.0", "MaxKernel": "27.99.99"})
		}
	}
	k["Add"] = add
	b, err = coreplist.WritePlist(cfg, false)
	if err != nil {
		return nil, err
	}
	if err := stageOut.MkdirAll(path.Dir(Config), 0o755); err != nil {
		return nil, err
	}
	if err := stageOut.WriteFile(Config, b, 0644); err != nil {
		return nil, err
	}
	return installed, nil
}

// kcMembers lists sorted bundle identifiers in an x86_64 MH_FILESET kernel collection.
func kcMembers(f io.ReaderAt) ([]string, error) {
	var h [32]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return nil, err
	}
	u := binary.LittleEndian.Uint32
	if u(h[:]) != 0xfeedfacf || u(h[4:]) != 0x01000007 || u(h[12:]) != 12 {
		return nil, errors.New("expected x86_64 MH_FILESET")
	}
	end := int64(32) + int64(u(h[20:]))
	pos := int64(32)
	var ids []string
	for range u(h[16:]) {
		if _, err := f.ReadAt(h[:8], pos); err != nil {
			return nil, err
		}
		cmd, size := u(h[:]), int64(u(h[4:]))
		if size < 8 || pos+size > end {
			return nil, errors.New("invalid collection load command")
		}
		if cmd == 0x80000035 {
			if size < 32 {
				return nil, errors.New("short fileset entry")
			}
			if _, err := f.ReadAt(h[:4], pos+24); err != nil {
				return nil, err
			}
			name := int64(u(h[:]))
			if name < 32 || name >= size || size-name > 65536 {
				return nil, errors.New("invalid fileset name")
			}
			b := make([]byte, size-name)
			if _, err := f.ReadAt(b, pos+name); err != nil {
				return nil, err
			}
			i := bytes.IndexByte(b, 0)
			if i <= 0 || !utf8.Valid(b[:i]) {
				return nil, errors.New("invalid fileset identifier")
			}
			ids = append(ids, string(b[:i]))
		}
		pos += size
	}
	slices.Sort(ids)
	return ids, nil
}
