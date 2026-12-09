package kit

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe"
)

// The proof uses the real set and target files. It writes only to a new folder
// and opens input archives by their individual row names.
func TestRealKitRecords(t *testing.T) {
	dir := os.Getenv("HAO_KIT_PROOF")
	if dir == "" {
		t.Skip("set HAO_KIT_PROOF to a new output folder")
	}
	top, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	testdir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if override := os.Getenv("HAO_KIT_SOURCE"); override != "" {
		top = override
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var retained map[string]string
	if p := os.Getenv("HAO_KIT_REFERENCES"); p != "" {
		if err := read(p, &retained); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"mbp92-26B131-beta-v0.0.1", "mbp92-26B131", "generic-26B131"} {
		t.Run(name, func(t *testing.T) {
			workDir := filepath.Join(dir, name)
			share := filepath.Join(workDir, "share")
			if err := os.MkdirAll(filepath.Join(share, "assembly-source"), 0755); err != nil {
				t.Fatal(err)
			}
			rows, err := place.OpenTree(top, name)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(top, "pipeline", "assemblies", name+".json")
			m := maker{Config: Config{Top: top, Assembly: path, Rows: rows}, temp: workDir, share: share, ctx: t.Context(), kdk: "KDK_26.7.3_25G342.kdk", checked: map[string]string{}}
			if err := read(path, &m.a); err != nil {
				t.Fatal(err)
			}
			tree, err := recipe.Open(top)
			if err != nil {
				t.Fatal(err)
			}
			m.tree = tree
			target := tree.TargetPath(m.a.Target)
			if err := read(target, &m.target); err != nil {
				t.Fatal(err)
			}
			p, err := tree.Plan(t.Context(), tree.SetPath(m.a.Set), target, m.a.Golden+"/"+m.a.Donor, recipe.PlanOptions{Skip: m.a.Skip})
			if err != nil {
				t.Fatal(err)
			}
			p.Steps = slices.DeleteFunc(p.Steps, func(s recipe.Step) bool { return s.Stage == "recovery" })
			m.plan = p
			if err := os.WriteFile(m.at("patches.txt"), []byte(p.Text()), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(m.at("optional.json"), p.Record(m.a.Skip), 0644); err != nil {
				t.Fatal(err)
			}
			if err := m.declared(); err != nil {
				t.Fatal(err)
			}
			for i, s := range p.Steps {
				src := filepath.Join(tree.Patches, s.Name)
				dst := m.at(stepDir(s.Stage, s.Name, i))
				if s.Stage == "oclp-hook" {
					src = filepath.Join(src, "src")
				}
				if exists(src) {
					if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(src, dst); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := os.MkdirAll(m.at("kdk", m.kdk), 0755); err != nil {
				t.Fatal(err)
			}
			hash := strings.Repeat("a", 64)
			if saved := retained[name]; saved != "" {
				var k struct {
					Config struct {
						Hash string `json:"copy_image_sha256"`
					}
				}
				if err := read(filepath.Join(saved, "kit.json"), &k); err != nil {
					t.Fatal(err)
				}
				hash = k.Config.Hash
				old, err := os.ReadFile(filepath.Join(saved, "patches.txt"))
				if err != nil {
					t.Fatal(err)
				}
				if string(old) != p.Text() {
					t.Fatal("recipe order or row names differ from saved build")
				}
				var want, got any
				if err := read(filepath.Join(saved, "optional.json"), &want); err != nil {
					t.Fatal(err)
				}
				if err := read(m.at("optional.json"), &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(want, got) {
					t.Fatal("optional recipes differ from saved build")
				}
			}
			if err := writeJSON(m.at("copy-inventory.json"), map[string]string{"image_sha256": hash}); err != nil {
				t.Fatal(err)
			}
			if err := m.configuration(); err != nil {
				t.Fatal(err)
			}
			reference := filepath.Join(workDir, "reference")
			cmd := exec.CommandContext(t.Context(), "python3.14", "-I", "-B", filepath.Join(testdir, "reference.py"), top, path, share, reference)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			render := func(dir string) any {
				k, err := assemble.ReadKit(dir)
				if err != nil {
					t.Fatal(err)
				}
				k.Dir = "/kit"
				c, err := k.Render(assemble.Rendering{Local: "/local", NoCryptexCache: true})
				if err != nil {
					t.Fatal(err)
				}
				var result any
				if err := json.Unmarshal(c.JSON(), &result); err != nil {
					t.Fatal(err)
				}
				return result
			}
			if !reflect.DeepEqual(render(share), render(reference)) {
				t.Fatal("rendered configurations differ")
			}
			if saved := retained[name]; saved != "" && !reflect.DeepEqual(render(share), render(saved)) {
				t.Fatal("configuration differs from saved build")
			}
			if record := os.Getenv("HAO_EFI_RECORD"); record != "" {
				m.checked["efi_record"] = record
				job := work.Begin(t.Context(), work.Plan{Layers: []work.Layer{{ID: "kit"}}, Steps: []work.Step{{ID: work.StepKit, Layer: "kit"}}}, func(r *work.Run) error {
					return r.Step(work.StepKit, func(ctx context.Context, rep *work.Report) error { m.ctx = ctx; m.rep = rep; return m.openCore() })
				})
				for range job.Events() {
				}
				if err := job.Wait(); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("%s: %d recipes, OpenCore: %t", m.a.Target, len(p.Steps), exists(m.at("assembly-source", "esp")))
		})
	}
}
