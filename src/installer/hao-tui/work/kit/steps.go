package kit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

func exists(path string) bool { _, err := os.Stat(path); return err == nil }
func stepDir(stage, name string, i int) string {
	parent := "hooks"
	if stage == "post" {
		parent = "post"
	}
	return filepath.Join(parent, fmt.Sprintf("%02d-%s", i+1, name))
}

func (m *maker) stageRecipes() error {
	g, _ := errgroup.WithContext(m.ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 4))
	for i, s := range m.plan.Steps {
		g.Go(func() error {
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
			// Go-native assembly executes every release hook and post directly; stop staging shell/Python stage scripts.
			_ = os.Remove(filepath.Join(dst, "kc-hook.sh"))
			_ = os.Remove(filepath.Join(dst, "apply.sh"))
			if script := filepath.Join(base, "make.sh"); exists(script) {
				out := filepath.Join(dst, "build")
				if err := m.buildInputs(s.Name, script, out); err != nil {
					return err
				}
				m.buildsMu.Lock()
				m.builds[s.Name] = out
				m.buildsMu.Unlock()
			}
			for _, row := range s.Inputs {
				if err := m.stage(row, filepath.Join(dst, "inputs", row)); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return g.Wait()
}

func (m *maker) writeManifest() error {
	if err := m.copy(m.at("pristine", "fl"), m.at("assembly-source", "fl")); err != nil {
		return err
	}
	if exists(m.at("pristine", "volgroup")) {
		if err := m.copy(m.at("pristine", "volgroup"), m.at("assembly-source", "volgroup")); err != nil {
			return err
		}
	}
	var digests []string
	for _, s := range m.plan.Steps {
		d := m.Digests[s.Name] // a release's whole digest, or a checkout's from docs/MANIFEST.md: MANIFEST.txt keeps 12
		if len(d) < 12 {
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
	target, ok := value.(*pyjson.Object)
	if !ok {
		return errors.New("target is not an object")
	}
	if err := writeObject(m.at("profile.json"), target.Get("oclp_hardware_profile"), 1); err != nil {
		return err
	}
	platform := target.Get("platform_data")
	if !target.Has("platform_data") {
		platform = pyjson.New()
	}
	if err := writeObject(m.at("target-data.json"), platform, 2); err != nil {
		return err
	}
	return m.declared()
}
func (m *maker) declared() error {
	out := pyjson.New()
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
		seed := pyjson.New()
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
		value := pyjson.New()
		value.Set("pack", pack)
		value.Set("files", slices.Compact(files))
		value.Set("seed", seed)
		out.Set(s.Name, value)
	}
	return writeObject(m.at("declared.json"), out, 2)
}
