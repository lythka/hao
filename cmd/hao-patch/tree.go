package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lythka/hao/internal/engine/patch"
	mk "github.com/lythka/hao/internal/engine/make"
	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/engine/recipe"
	"github.com/lythka/hao/internal/engine/schema3"
)

// checkSpecsCmd validates Format 1 (edits/*.json) and Format 2 (changes/*.json) specs with work/patch/make.ReadSpec.
func checkSpecsCmd() *cobra.Command {
	var top string
	cmd := &cobra.Command{
		Use:   "check-specs [SPEC...]",
		Short: "validate Format 1 and Format 2 edit/change specs (or all specs under --top)",
		RunE: func(cmd *cobra.Command, args []string) error {
			var specs []string
			var problems []string
			if top != "" {
				patchesDir := filepath.Join(top, "patches")
				entries, err := os.ReadDir(patchesDir)
				if err != nil {
					return err
				}
				for _, e := range entries {
					if !e.IsDir() {
						continue
					}
					rdir := filepath.Join(patchesDir, e.Name())
					pjson := filepath.Join(rdir, "patch.json")
					raw, err := os.ReadFile(pjson)
					if err != nil {
						continue
					}
					v, err := pyjson.Decode(raw)
					obj, _ := v.(*pyjson.Object)
					if err != nil || obj == nil {
						problems = append(problems, fmt.Sprintf("%s: unreadable patch.json", e.Name()))
						continue
					}
					declared := map[string]string{} // rel spec path -> declared target path
					if files, ok := obj.Get("files").([]any); ok {
						for _, f := range files {
							fo, _ := f.(*pyjson.Object)
							if fo == nil {
								continue
							}
							hasE, hasC := fo.Has("edits"), fo.Has("changes")
							if hasE && hasC {
								problems = append(problems, fmt.Sprintf("%s: %s declares both edits and changes", e.Name(), fo.Str("path")))
								continue
							}
							var rels []string
							if hasE {
								if s := fo.Str("edits"); s != "" {
									rels = []string{s}
								}
							} else if hasC {
								switch cv := fo.Get("changes").(type) {
								case string:
									if cv != "" {
										rels = []string{cv}
									}
								case []any:
									for _, x := range cv {
										if s, ok := x.(string); ok && s != "" {
											rels = append(rels, s)
										}
									}
								}
							}
							for _, rel := range rels {
								declared[rel] = fo.Str("path")
								specs = append(specs, filepath.Join(rdir, rel))
							}
						}
					}
					for _, sub := range []string{"edits", "changes"} {
						dir := filepath.Join(rdir, sub)
						des, err := os.ReadDir(dir)
						if err != nil {
							continue
						}
						for _, de := range des {
							if !de.IsDir() && strings.HasSuffix(de.Name(), ".json") {
								rel := sub + "/" + de.Name()
								if _, ok := declared[rel]; !ok {
									problems = append(problems, fmt.Sprintf("%s: %s is not declared in patch.json", e.Name(), rel))
								}
							}
						}
					}
					for rel, wantPath := range declared {
						full := filepath.Join(rdir, rel)
						b, err := os.ReadFile(full)
						if err != nil {
							problems = append(problems, fmt.Sprintf("%s: %s: %v", e.Name(), rel, err))
							continue
						}
						sp, err := mk.ReadSpec(b)
						if err != nil {
							problems = append(problems, fmt.Sprintf("%s: %s: %v", e.Name(), rel, err))
							continue
						}
						if sp.Path != wantPath {
							problems = append(problems, fmt.Sprintf("%s: %s declares path %q, patch.json has %q", e.Name(), rel, sp.Path, wantPath))
						}
						if strings.HasPrefix(rel, "changes/") && sp.Format != 2 {
							problems = append(problems, fmt.Sprintf("%s: %s has format %d, expected 2", e.Name(), rel, sp.Format))
						}
						if strings.HasPrefix(rel, "edits/") && sp.Format != 1 {
							problems = append(problems, fmt.Sprintf("%s: %s has format %d, expected 1", e.Name(), rel, sp.Format))
						}
					}
					problems = append(problems, mk.LintSigning(rdir)...)
				}
				// Also validate any unified *.patch.json (schema: 3) files under patches/.
				v3Patches, err := schema3.Discover(patchesDir)
				if err != nil {
					problems = append(problems, fmt.Sprintf("schema3: %v", err))
				} else {
					for _, vp := range v3Patches {
						specs = append(specs, filepath.Join(patchesDir, vp.ID+".patch.json"))
					}
				}
			}
			for _, arg := range args {
				b, err := os.ReadFile(arg)
				if err != nil {
					problems = append(problems, fmt.Sprintf("%s: %v", arg, err))
					continue
				}
				if _, err := mk.ReadSpec(b); err != nil {
					problems = append(problems, fmt.Sprintf("%s: %v", arg, err))
				}
				specs = append(specs, arg)
			}
			slices.Sort(problems)
			for _, p := range problems {
				fmt.Fprintln(cmd.ErrOrStderr(), "  problem:", p)
			}
			if len(problems) > 0 {
				return &mk.Refused{Why: fmt.Sprintf("%d spec problems found across %d specs", len(problems), len(specs))}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ok: %d specs valid\n", len(specs))
			return nil
		},
	}
	cmd.Flags().StringVar(&top, "top", "", "repository root containing patches/")
	return cmd
}

// convertTreeCmd converts every Format 1 patches/*/edits/*.json in a repo into Format 2 patches/*/changes/*.json.
func convertTreeCmd() *cobra.Command {
	var top string
	var write, removeOld, asJSON bool
	cmd := &cobra.Command{
		Use:   "convert-tree",
		Short: "convert Format 1 patches/*/edits/*.json across a repo to Format 2 patches/*/changes/*.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			patchesDir := filepath.Join(top, "patches")
			entries, err := os.ReadDir(patchesDir)
			if err != nil {
				return err
			}
			type convRow struct {
				Recipe string   `json:"recipe"`
				Old    string   `json:"old"`
				New    []string `json:"new"`
				Kinds  []string `json:"kinds"`
				Notes  []string `json:"notes,omitempty"`
			}
			var rows []convRow
			counts := map[string]int{}
			splits := 0
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				rname := e.Name()
				rdir := filepath.Join(patchesDir, rname)
				pjsonPath := filepath.Join(rdir, "patch.json")
				raw, err := os.ReadFile(pjsonPath)
				if err != nil {
					continue
				}
				v, err := pyjson.Decode(raw)
				obj, _ := v.(*pyjson.Object)
				if err != nil || obj == nil {
					return fmt.Errorf("%s: unreadable patch.json: %w", rname, err)
				}
				filesList, _ := obj.Get("files").([]any)
				if len(filesList) == 0 {
					continue
				}
				changed := false
				newFiles := make([]any, 0, len(filesList))
				var oldToRemove []string

				for _, item := range filesList {
					fo, _ := item.(*pyjson.Object)
					if fo == nil || !fo.Has("edits") {
						newFiles = append(newFiles, item)
						continue
					}
					rel := fo.Str("edits")
					full := filepath.Join(rdir, rel)
					specRaw, err := os.ReadFile(full)
					if err != nil {
						return fmt.Errorf("%s %s: %w", rname, rel, err)
					}
					oldSpec, err := mk.ReadSpec(specRaw)
					if err != nil {
						return fmt.Errorf("%s %s: %w", rname, rel, err)
					}
					short := strings.TrimSuffix(filepath.Base(rel), ".json")
					converted, err := mk.Convert(short, oldSpec)
					if err != nil {
						return fmt.Errorf("%s %s: %w", rname, rel, err)
					}
					if len(converted) > 1 {
						splits++
					}
					var newNames, kinds, notes []string
					for _, c := range converted {
						text, err := c.Spec.Marshal()
						if err != nil {
							return fmt.Errorf("%s %s: %w", rname, c.Name, err)
						}
						// Round-trip verify with mk.ReadSpec before writing anything.
						if _, err := mk.ReadSpec(text); err != nil {
							return fmt.Errorf("%s changes/%s failed Format 2 check: %w", rname, c.Name, err)
						}
						if write {
							cdir := filepath.Join(rdir, "changes")
							if err := os.MkdirAll(cdir, 0o755); err != nil {
								return err
							}
							if err := os.WriteFile(filepath.Join(cdir, c.Name), text, 0o644); err != nil {
								return err
							}
						}
						newRel := "changes/" + c.Name
						newNames = append(newNames, newRel)
						kinds = append(kinds, c.Spec.Kind)
						counts[c.Spec.Kind]++
						notes = append(notes, c.Spec.Notes...)
					}
					// Keep one files entry per declared path: string for 1 spec, list of strings for split specs.
					var changesVal any = newNames[0]
					if len(newNames) > 1 {
						listVal := make([]any, len(newNames))
						for i, s := range newNames {
							listVal[i] = s
						}
						changesVal = listVal
					}
					clone := pyjson.New()
					for k, val := range fo.All() {
						if k == "edits" {
							clone.Set("changes", changesVal)
						} else {
							clone.Set(k, val)
						}
					}
					newFiles = append(newFiles, clone)
					rows = append(rows, convRow{Recipe: rname, Old: rel, New: newNames, Kinds: kinds, Notes: notes})
					oldToRemove = append(oldToRemove, full)
					changed = true
				}
				if changed && write {
					obj.Set("files", newFiles)
					outBytes := append(pyjson.Dumps(obj, 1, false), '\n')
					if err := os.WriteFile(pjsonPath, outBytes, 0o644); err != nil {
						return err
					}
					if removeOld {
						for _, p := range oldToRemove {
							_ = os.Remove(p)
						}
						_ = os.Remove(filepath.Join(rdir, "edits"))
					}
				}
			}
			if asJSON {
				b, _ := json.MarshalIndent(map[string]any{"converted": len(rows), "splits": splits, "kinds": counts, "rows": rows}, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return nil
			}
			mode := "dry-run"
			if write {
				mode = "wrote"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %d Format 1 specs -> %d Format 2 files (%d split): %v\n",
				mode, len(rows), counts[patch.KindBytes]+counts[patch.KindDoc]+counts[patch.KindLate]+counts[patch.KindSplice], splits, counts)
			for _, r := range rows {
				if len(r.Notes) > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "  note %s %s -> %v: %s\n", r.Recipe, r.Old, r.New, strings.Join(r.Notes, "; "))
				}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&top, "top", ".", "repository root containing patches/")
	f.BoolVar(&write, "write", false, "write changes/*.json and update patch.json")
	f.BoolVar(&removeOld, "remove-old", false, "remove migrated edits/*.json files (requires --write)")
	f.BoolVar(&asJSON, "json", false, "emit full conversion report as JSON")
	return cmd
}

// buildPackCmd compiles all applicable Format 1/2 specs for a set/target/build into one verified patches.haop pack.
func buildPackCmd() *cobra.Command {
	var top, set, target, build, system, baseRoot, scope, out string
	cmd := &cobra.Command{
		Use:   "build-pack",
		Short: "compile a set's declared recipe changes into one verified patches.haop pack",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if set == "" || target == "" || build == "" || out == "" {
				return errors.New("required flags: --set, --target, --build, --out")
			}
			t, err := recipe.Open(top)
			if err != nil {
				return err
			}
			golden, donor := "", build
			if g, d, ok := strings.Cut(build, "/"); ok {
				golden, donor = g, d
			}
			res, err := recipe.BuildPack(cmd.Context(), recipe.BuildPackConfig{
				Tree:     t,
				Set:      t.SetPath(set),
				Target:   t.TargetPath(target),
				Golden:   golden,
				Donor:    donor,
				System:   system,
				BaseRoot: baseRoot,
				Scope:    scope,
				Out:      out,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %d patches (%d bytes, %d doc, %d late), %d bytes, sha256 %s\n  copied %d bytes, inserted %d bytes, skipped %d, chain gaps %d\n",
				res.Path, res.Patches, res.Bytes, res.Docs, res.Late, res.Size, res.SHA256,
				res.CopiedBytes, res.InsertedBytes, len(res.Skipped), len(res.ChainProblems))
			for _, g := range res.ChainProblems {
				fmt.Fprintln(cmd.ErrOrStderr(), "  chain gap:", g)
			}
			if len(res.ChainProblems) > 0 {
				return &mk.Refused{Why: fmt.Sprintf("%d chain gaps in pack", len(res.ChainProblems))}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&top, "top", ".", "repository root")
	f.StringVar(&set, "set", "", "set or profile name")
	f.StringVar(&target, "target", "", "target name")
	f.StringVar(&build, "build", "", "GOLDEN/DONOR or DONOR build")
	f.StringVar(&system, "system", "", "mounted macOS 27 System root (read-only)")
	f.StringVar(&baseRoot, "base-root", "", "mounted Recovery BaseSystem root (read-only)")
	f.StringVar(&scope, "scope", patch.ScopeLocal, "release or local")
	f.StringVar(&out, "out", "", "output patches.haop path")
	return cmd
}
