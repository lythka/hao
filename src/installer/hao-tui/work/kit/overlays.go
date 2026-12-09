package kit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
	"howett.net/plist"
)

func (m *maker) overlays() error {
	relative := filepath.Join(stepDir(m.plan.Steps[1].Stage, m.plan.Steps[1].Name, 1), "inputs", "golden_gate_userspace", "filesystem.dmg")
	root, err := os.OpenRoot(m.checked["golden_gate_userspace"])
	if err != nil {
		return err
	}
	sum, err := files.Digest(m.ctx, root, "filesystem.dmg", m.rep)
	root.Close()
	if err != nil {
		return err
	}
	return apple27.Mounted(m.ctx, m.rep, m.temp, m.at(relative), func(root *os.Root) error {
		var version struct {
			Build string `plist:"ProductBuildVersion"`
		}
		b, err := root.ReadFile("System/Library/CoreServices/SystemVersion.plist")
		if err != nil {
			return err
		}
		if _, err := plist.Unmarshal(b, &version); err != nil {
			return err
		}
		if version.Build != m.a.Golden {
			return fmt.Errorf("the system image is build %s, expected %s", version.Build, m.a.Golden)
		}
		if err := m.overlayFiles(root.Name()); err != nil {
			return err
		}
		return inventory(m.ctx, root, sum, m.at("copy-inventory.json"))
	}, "-owners", "off")
}
func (m *maker) overlayFiles(system string) error {
	out := filepath.Join(m.temp, "overlays")
	packs, err := m.tree.PlanPacks(m.plan)
	if err != nil {
		return err
	}
	expanded := map[string]string{"kdk": m.at("kdk", m.kdk)}
	res, err := recipe.Make(m.ctx, m.rep, recipe.Config{Tree: m.tree, Set: m.setPath, Target: m.targetPath, Golden: m.a.Golden, Donor: m.a.Donor, Out: out, System: system, Packs: packs, Builds: m.builds, Checked: m.checked, Expanded: expanded, Edits: m.Edits})
	if err != nil {
		return err
	}
	opts := recipe.InstallOptions{System: system, Pinned: map[string]string{}}
	if folder := m.builds[m.a.CacheHook]; folder != "" {
		var inv struct {
			Files []struct {
				View, Path, SHA256 string
				Identity           string `json:"code_identity"`
			}
		}
		file := filepath.Join(folder, "cache", "inputs.json")
		if err := read(file, &inv); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		made := map[string]string{}
		for _, o := range res.Report {
			for _, p := range o.Paths {
				made[p] = o.Pack
			}
		}
		for _, f := range inv.Files {
			if f.View != "system" {
				continue
			}
			p := strings.TrimLeft(f.Path, "/")
			if !fs.ValidPath(p) {
				return fmt.Errorf("invalid cache input path %q", p)
			}
			if pack := made[p]; pack != "" && f.Identity != "" {
				bytes, err := os.ReadFile(filepath.Join(out, pack, "files", p))
				if err != nil {
					return err
				}
				id, err := codeIdentity(bytes)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				if id == f.Identity {
					continue
				}
			}
			opts.Pinned[p] = f.SHA256
		}
	}
	plan, err := m.tree.InstallPlan(m.plan.Steps, res, out, opts)
	if err != nil {
		return err
	}
	b, err := pyjson.Encode(plan, pyjson.Style{Indent: 2})
	if err != nil {
		return err
	}
	if err := os.WriteFile(m.at("overlay-plan.json"), append(b, '\n'), 0644); err != nil {
		return err
	}
	var install struct {
		Steps []struct{ Files []struct{ Path, Pack string } }
	}
	if err := json.Unmarshal(b, &install); err != nil {
		return err
	}
	for _, s := range install.Steps {
		for _, f := range s.Files {
			if !fs.ValidPath(f.Path) || f.Path == "." || !plain(f.Pack) {
				return fmt.Errorf("invalid overlay path %q in pack %q", f.Path, f.Pack)
			}
			from := filepath.Join(out, f.Pack, "files", f.Path)
			to := m.at("overlay-files", f.Path)
			if err := os.MkdirAll(filepath.Dir(to), 0755); err != nil {
				return err
			}
			if err := os.Link(from, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// Inventory counts hardlinked files once. Groups are identifiers internal to
// this file. Assigning them in path order makes the census repeatable.
func inventory(ctx context.Context, root *os.Root, sum, out string) error {
	type inode struct {
		device int32
		number uint64
	}
	groups := map[inode]int{}
	entries := map[string][2]int64{}
	unread := []string{}
	var total int64
	err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if e := context.Cause(ctx); e != nil {
			return e
		}
		if errors.Is(err, os.ErrPermission) {
			unread = append(unread, path)
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		stat := st.Sys().(*syscall.Stat_t)
		key := inode{stat.Dev, stat.Ino}
		size := int64(0)
		if st.Mode().IsRegular() {
			size = st.Size()
		}
		group, ok := groups[key]
		if !ok {
			group = len(groups)
			groups[key] = group
			total += size
		}
		entries[path] = [2]int64{int64(group), size}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(unread)
	return writeJSON(out, map[string]any{"format": 1, "image_sha256": sum, "entries": entries, "files": len(entries), "bytes": total, "unread": unread})
}
