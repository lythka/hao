package kit

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

func (m *maker) configuration() error {
	const kit = "${KIT}"
	const local = "${LOCAL}"
	var inventory struct {
		Hash string `json:"image_sha256"`
	}
	if err := read(m.at("copy-inventory.json"), &inventory); err != nil {
		return err
	}
	obj := func(fields ...any) pyjson.Object {
		out := pyjson.Object{}
		for i := 0; i < len(fields); i += 2 {
			out.Set(fields[i].(string), fields[i+1])
		}
		return out
	}
	hooks, posts := []any{}, []any{}
	for i, s := range m.plan.Steps {
		dir := stepDir(s.Stage, s.Name, i)
		script := func(name string) any {
			if exists(m.at(dir, name)) {
				return local + "/" + dir + "/" + name
			}
			return nil
		}
		if s.Stage == "oclp-hook" {
			hooks = append(hooks, obj("name", s.Name, "kc_hook", script("kc-hook.sh")))
		} else {
			posts = append(posts, obj("name", s.Name, "script", script("apply.sh"), "folder", local+"/"+dir))
		}
	}
	var hardware any
	if m.a.Inputs["hardware"] != "" {
		hardware = obj("tool", local+"/source/hardware/apply", "artifact", kit+"/assembly-inputs/hardware")
	}
	// This is also the order in which the assembler installs the donors.
	donors := pyjson.Object{}
	for _, role := range []string{"native", "extensions", "boot", "driverkit", "recovery"} {
		donors.Set(role, kit+"/assembly-inputs/"+role)
	}
	config := obj(
		"copy_inventory", kit+"/copy-inventory.json",
		"copy_image_sha256", inventory.Hash,
		"work", local+"/work",
		"size_bytes", m.a.Size,
		"name", m.a.Name,
		"python", local+"/py/bin/python3.12",
		"layout_helper", local+"/source/golden-layout.py",
		"pristine_script", local+"/source/golden-pristine.sh",
		"payload", kit+"/hooks/02-golden-gate-userspace/inputs/golden_gate_userspace",
		"kernel", local+"/hooks/01-darwin27-kernel/inputs/darwin27_kernel",
		"kdk", kit+"/kdk/"+m.kdk,
		"kdk_preparer", local+"/source/kdk_intel_payload.py",
		"fl", local+"/source/fl",
		"donor_tool", local+"/source/tahoe-donors/make",
		"donors", donors,
		"esp", local+"/source/esp",
		"hardware", hardware,
		"declared", kit+"/declared.json",
		"hooks", hooks,
		"posts", posts,
		"environment", obj("PYTHONPATH", local+"/site", "PYTHONDONTWRITEBYTECODE", "1", "TMPDIR", local+"/tmp", "S", kit, "OCLP", kit+"/oclp", "HAO_TARGET_MODEL", m.target.Model, "HAO_TARGET_DATA", kit+"/target-data.json"),
		"overlays", obj("plan", kit+"/overlay-plan.json", "files", kit+"/overlay-files", "installer", local+"/source/golden-overlays.py", "livepatch", local+"/source/livepatch.py"),
	)
	if m.a.CacheHook != "" {
		config.Set("cache_rebuild_hook", m.a.CacheHook)
	}
	record := obj("schema", 1, "assembly", strings.TrimSuffix(filepath.Base(m.Assembly), ".json"), "python_dirs", obj("arm64", "py", "x86_64", "py-x86_64"), "config", config)
	if err := writeObject(m.at("kit.json"), record, 2); err != nil {
		return err
	}
	k, err := assemble.ReadKit(m.share)
	if err != nil {
		return err
	}
	k.Dir = "/private/var/ssdshare"
	render, err := k.Render(assemble.Rendering{Local: "/Volumes/builder-work/job"})
	if err != nil {
		return err
	}
	return os.WriteFile(m.at("guest-config.json"), render.JSON(), 0644)
}

func writeObject(path string, value any, indent int) error {
	b, err := pyjson.Encode(value, pyjson.Style{Indent: indent})
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(bytes.TrimSuffix(b, []byte{'\n'}), '\n'), 0644)
}
