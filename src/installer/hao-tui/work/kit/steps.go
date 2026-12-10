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

// nativeStageRecipes lists the Go-native recipes whose assemble-time hook or post reads runtime files
// or inputs from its staged folder. All other recipes are overlay-only (or read only a.config.Payload /
// mounted volumes): their inputs are verified into m.temp via m.take for kit:overlays and are not
// duplicated into the published kit or copied into local/ during assembly.
var nativeStageRecipes = map[string]bool{
	"darwin27-kernel":                  true,
	"golden-gate-userspace":            true,
	"hao-runtime":                      true,
	"hao-runtime-fold":                 true,
	"hao-runtime-fold-catalog":         true,
	"golden-gate-shared-cache":         true,
	"golden-gate-shared-cache-catalog": true,
	"golden-gate-shared-cache-install": true,
	"opencore-mbp92":                   true,
	"opencore-generic":                 true,
	"hao-opencore":                     true,
	"dev-capture":                      true,
	"dev-diagnostics":                  true,
}

func (m *maker) stageRecipes() error {
	// Pass 1: stage native runtime recipes into m.share first so shared rows (e.g. golden_gate_userspace,
	// hao_runtime) are verified directly in m.share before overlay-only recipes reference them via m.take.
	g1, _ := errgroup.WithContext(m.ctx)
	g1.SetLimit(min(runtime.GOMAXPROCS(0), 4))
	for i, s := range m.plan.Steps {
		if !nativeStageRecipes[s.Name] {
			continue
		}
		g1.Go(func() error {
			base := filepath.Join(m.tree.Patches, s.Name)
			dst := m.at(stepDir(s.Stage, s.Name, i))
			if s.Stage == "oclp-hook" {
				src := filepath.Join(base, "src")
				if exists(src) {
					if err := m.copy(src, dst); err != nil {
						return err
					}
				}
				if exists(filepath.Join(dst, "hook.sh")) {
					return fmt.Errorf("%s has a Tahoe-first hook", s.Name)
				}
				_ = os.Remove(filepath.Join(dst, "kc-hook.sh"))
			} else {
				// Native post recipes only read src/, read-from-share.txt, build/, and inputs/ — never tests/ or changes/.
				if src := filepath.Join(base, "src"); exists(src) {
					if err := m.copy(src, filepath.Join(dst, "src")); err != nil {
						return err
					}
				}
				if rfs := filepath.Join(base, "read-from-share.txt"); exists(rfs) {
					if err := m.copy(rfs, filepath.Join(dst, "read-from-share.txt")); err != nil {
						return err
					}
				}
			}
			if err := os.MkdirAll(filepath.Join(dst, "inputs"), 0o755); err != nil {
				return err
			}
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
	if err := g1.Wait(); err != nil {
		return err
	}

	// Pass 2: overlay-only recipes (and payload-only native steps) verify inputs into m.temp via m.take
	// for kit:overlays and leave only a lightweight directory marker in m.share.
	g2, _ := errgroup.WithContext(m.ctx)
	g2.SetLimit(min(runtime.GOMAXPROCS(0), 4))
	for i, s := range m.plan.Steps {
		if nativeStageRecipes[s.Name] {
			continue
		}
		g2.Go(func() error {
			base := filepath.Join(m.tree.Patches, s.Name)
			dst := m.at(stepDir(s.Stage, s.Name, i))
			if s.Stage == "oclp-hook" && exists(filepath.Join(base, "src", "hook.sh")) {
				return fmt.Errorf("%s has a Tahoe-first hook", s.Name)
			}
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			if script := filepath.Join(base, "make.sh"); exists(script) {
				out := filepath.Join(m.temp, "builds", s.Name)
				if err := m.buildInputs(s.Name, script, out); err != nil {
					return err
				}
				m.buildsMu.Lock()
				m.builds[s.Name] = out
				m.buildsMu.Unlock()
			}
			for _, row := range s.Inputs {
				if _, err := m.take(row); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return g2.Wait()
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
