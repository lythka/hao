package kit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func exists(path string) bool { _, err := os.Stat(path); return err == nil }
func stepDir(stage, name string, i int) string {
	parent := "hooks"
	if stage == "post" {
		parent = "post"
	}
	return filepath.Join(parent, fmt.Sprintf("%02d-%s", i+1, name))
}

func (m *maker) steps() error {
	for i, s := range m.plan.Steps {
		base := filepath.Join(m.tree.Patches, s.Name)
		dst := m.at(stepDir(s.Stage, s.Name, i))
		src := base
		if s.Stage == "oclp-hook" {
			src = filepath.Join(base, "src")
		}
		if exists(src) {
			if err := m.copy(src, dst); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Join(dst, "inputs"), 0755); err != nil {
			return err
		}
		if s.Stage == "oclp-hook" && exists(filepath.Join(dst, "hook.sh")) {
			return fmt.Errorf("%s has a Tahoe-first hook", s.Name)
		}
		if script := filepath.Join(base, "make.sh"); exists(script) {
			out := filepath.Join(dst, "build")
			if err := m.buildInputs(s.Name, script, out); err != nil {
				return err
			}
			m.builds[s.Name] = out
		}
		for _, row := range s.Inputs {
			if err := m.stage(row, filepath.Join(dst, "inputs", row)); err != nil {
				return err
			}
		}
	}
	pipeline := filepath.Join(m.Top, "pipeline")
	stages := filepath.Join(pipeline, "stages")
	for _, n := range []string{"golden-image.py", "golden-layout.py", "golden-pristine.sh", "golden-workspace.py", "recovery-tools.py", "copy-hooks.py", "golden-assemble.sh", "golden-overlays.py"} {
		if err := m.copy(filepath.Join(stages, n), m.at("assembly-source", n)); err != nil {
			return err
		}
	}
	for dst, src := range map[string]string{
		"copy-hooks.py":                        filepath.Join(stages, "copy-hooks.py"),
		"assembly-source/kit.py":               filepath.Join(pipeline, "kit.py"),
		"assembly-source/livepatch.py":         filepath.Join(m.Top, "tools", "hao", "src", "livepatch.py"),
		"assembly-source/kdk_intel_payload.py": m.at("oclp", "opencore_legacy_patcher", "sys_patch", "utilities", "kdk_intel_payload.py"),
		"assembly-source/fl":                   m.at("pristine", "fl"),
		"assembly-source/tahoe-donors":         filepath.Join(m.Top, "src", "host-tools", "tahoe-donors"),
	} {
		if err := m.copy(src, m.at(dst)); err != nil {
			return err
		}
	}
	if p := filepath.Join(stages, "recovery-commands-"+m.a.Donor+".txt"); exists(p) {
		if err := m.copy(p, m.at("assembly-source", "recovery-commands.txt")); err != nil {
			return err
		}
	}
	if m.a.Inputs["hardware"] != "" {
		if err := m.copy(m.at("assembly-inputs", "hardware", "install-tools"), m.at("assembly-source", "hardware")); err != nil {
			return err
		}
	}
	var digests []string
	for _, s := range m.plan.Steps {
		d := m.Digests[s.Name]
		if len(d) != 64 {
			return fmt.Errorf("the release has no digest for recipe %s", s.Name)
		}
		digests = append(digests, s.Name, d[:12])
	}
	row, _ := m.row("kdk")
	manifest := fmt.Sprintf("oclp %s (%s), PatcherSupportPkg %s\nkdk %s (%s)\nset %s: %s\nfoundation golden-first\n", m.revision, m.a.OCLP, m.psp, m.kdk, row.SHA256[:16], m.a.Set, strings.Join(digests, " "))
	if err := os.WriteFile(m.at("MANIFEST.txt"), []byte(manifest), 0644); err != nil {
		return err
	}
	data, err := os.ReadFile(m.targetPath)
	if err != nil {
		return err
	}
	value, err := pyjson.Decode(data)
	if err != nil {
		return err
	}
	target, ok := value.(pyjson.Object)
	if !ok {
		return errors.New("target is not an object")
	}
	profile, _ := target.Get("oclp_hardware_profile")
	if err := writeObject(m.at("profile.json"), profile, 1); err != nil {
		return err
	}
	platform, has := target.Get("platform_data")
	if !has {
		platform = pyjson.Object{}
	}
	if err := writeObject(m.at("target-data.json"), platform, 2); err != nil {
		return err
	}
	return m.declared()
}
func (m *maker) declared() error {
	out := pyjson.Object{}
	for _, s := range m.plan.Steps {
		var p struct {
			Pack  *string
			Files []struct {
				Path, Layer, Content string
				Reason               *string
			}
		}
		if err := read(filepath.Join(m.tree.Patches, s.Name, "patch.json"), &p); err != nil {
			return err
		}
		files := []string{}
		seed := pyjson.Object{}
		for _, f := range p.Files {
			if f.Path != "" && f.Layer == "" {
				files = append(files, f.Path)
			}
			if f.Content == "seed" {
				var reason any
				if f.Reason != nil {
					reason = *f.Reason
				}
				seed.Set(f.Path, reason)
			}
		}
		slices.Sort(files)
		var pack any
		if p.Pack != nil {
			pack = *p.Pack
		}
		value := pyjson.Object{}
		value.Set("pack", pack)
		value.Set("files", slices.Compact(files))
		value.Set("seed", seed)
		out.Set(s.Name, value)
	}
	return writeObject(m.at("declared.json"), out, 2)
}

func (m *maker) weaken() error {
	p := m.at("py-x86_64", "bin", "python3.12")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if len(b) < 32 || binary.LittleEndian.Uint32(b) != 0xfeedfacf {
		return errors.New("the Recovery Python is not a thin 64-bit Mach-O")
	}
	commands := binary.LittleEndian.Uint32(b[16:])
	changed := false
	off := 32
	for range commands {
		if len(b)-off < 8 {
			return errors.New("truncated load command")
		}
		cmd := binary.LittleEndian.Uint32(b[off:])
		size := int(binary.LittleEndian.Uint32(b[off+4:]))
		if size < 8 || size > len(b)-off {
			return errors.New("invalid load command size")
		}
		if cmd == 12 {
			if size < 24 {
				return errors.New("truncated library load command")
			}
			n := int(binary.LittleEndian.Uint32(b[off+8:]))
			if n < 24 || n >= size {
				return errors.New("invalid library name")
			}
			name, _, ok := bytes.Cut(b[off+n:off+size], []byte{0})
			if !ok {
				return errors.New("unterminated library name")
			}
			for _, lib := range []string{"libedit", "libncurses", "libpanel"} {
				if strings.Contains(string(name), lib) {
					binary.LittleEndian.PutUint32(b[off:], 0x80000018)
					changed = true
					break
				}
			}
		}
		off += size
	}
	if !changed {
		return nil
	}
	if err := os.WriteFile(p, b, 0755); err != nil {
		return err
	}
	return m.command("/usr/bin/codesign", "-f", "-s", "-", p)
}
