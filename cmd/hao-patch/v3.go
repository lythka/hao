package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	mk "github.com/lythka/hao/internal/engine/make"
	"github.com/lythka/hao/internal/engine/schema3"
)

func v3Cmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "v3",
		Short: "validate, digest, plan, and migrate unified *.patch.json (schema: 3) patches",
	}
	cmd.AddCommand(v3CheckCmd(), v3DigestCmd(), v3PlanCmd(), v3MigrateCmd())
	return cmd
}

func v3CheckCmd() *cobra.Command {
	var dir string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check [FILE...]",
		Short: "validate *.patch.json (schema: 3) files",
		RunE: func(cmd *cobra.Command, args []string) error {
			var patches []*schema3.Patch
			if len(args) > 0 {
				for _, arg := range args {
					p, err := schema3.LoadFile(arg)
					if err != nil {
						return &mk.Refused{Why: err.Error()}
					}
					patches = append(patches, p)
				}
			} else {
				var err error
				patches, err = schema3.Discover(dir)
				if err != nil {
					return &mk.Refused{Why: err.Error()}
				}
			}
			type row struct {
				ID            string `json:"id"`
				Version       int    `json:"version"`
				Status        string `json:"status"`
				Stage         string `json:"stage"`
				Pack          string `json:"pack"`
				ContentDigest string `json:"content_digest"`
				ProvenCount   int    `json:"proven_count"`
			}
			rows := make([]row, 0, len(patches))
			for _, p := range patches {
				d, err := p.ContentDigest()
				if err != nil {
					return err
				}
				rows = append(rows, row{
					ID:            p.ID,
					Version:       p.Version,
					Status:        string(p.Status),
					Stage:         p.Stage,
					Pack:          p.Pack,
					ContentDigest: d,
					ProvenCount:   len(p.ProvenOn),
				})
			}
			if asJSON {
				raw, _ := json.MarshalIndent(rows, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			for _, r := range rows {
				fmt.Fprintf(cmd.OutOrStdout(), "%-28s v%-3d %-12s %-10s %-14s %s  proven=%d\n",
					r.ID, r.Version, r.Status, r.Stage, r.Pack, r.ContentDigest[:12], r.ProvenCount)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ok: %d schema 3 patch(es) valid\n", len(rows))
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "patches", "directory to scan recursively for *.patch.json")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func v3DigestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "digest FILE",
		Short: "print the canonical content digest (excluding proven_on) of a *.patch.json",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := schema3.LoadFile(args[0])
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			d, err := p.ContentDigest()
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), d)
			return nil
		},
	}
}

func v3PlanCmd() *cobra.Command {
	var dir string
	var env schema3.TargetEnv
	var opts schema3.SelectOptions
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "resolve an ordered schema: 3 patch plan for a target environment and status toggles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			patches, err := schema3.Discover(dir)
			if err != nil {
				return err
			}
			plan, err := schema3.Plan(patches, env, opts)
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			if asJSON {
				raw, _ := json.MarshalIndent(plan, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "plan %s  os=%s donor=%s cpu=%s gpu=%s firmware=%s  selected=%d skipped=%d\n",
				plan.Digest[:12], env.OS, env.Donor, env.CPU, env.GPU, env.Firmware, len(plan.Selected), len(plan.Skipped))
			for i, entry := range plan.Selected {
				p := entry.Patch
				fmt.Fprintf(w, "  %2d. %-26s %-10s %-12s %s\n",
					i+1, p.ID, p.Stage, p.Status, entry.ContentDigest[:12])
			}
			if len(plan.Skipped) > 0 {
				fmt.Fprintln(w, "skipped:")
				for _, sk := range plan.Skipped {
					fmt.Fprintf(w, "  - %-26s (%s): %s\n", sk.ID, sk.Status, sk.Reason)
				}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&dir, "dir", "patches", "directory to scan recursively for *.patch.json")
	f.StringVar(&env.OS, "os", "", "target macOS build (e.g. 26B131)")
	f.StringVar(&env.Donor, "donor", "", "donor macOS build (e.g. 25G342)")
	f.StringVar(&env.CPU, "cpu", "x86_64", "target CPU")
	f.StringVar(&env.GPU, "gpu", "", "target GPU family (e.g. intel-ivb)")
	f.StringVar(&env.Firmware, "firmware", "none", "target firmware (none, t1, t2)")
	f.BoolVar(&opts.Release, "release", false, "enforce release policy (refuse dev patches)")
	f.BoolVar(&opts.RequireProof, "require-proof", false, "require proven_on record in release mode")
	f.StringSliceVar(&opts.EnableExperimental, "experimental", nil, "enable experimental patch ID(s)")
	f.StringSliceVar(&opts.Disable, "disable", nil, "disable patch ID(s)")
	f.StringSliceVar(&opts.IncludeDev, "include-dev", nil, "include dev patch ID(s) (non-release only)")
	f.BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func v3MigrateCmd() *cobra.Command {
	var top string
	var write bool
	var skip []string
	cmd := &cobra.Command{
		Use:   "migrate [RECIPE...]",
		Short: "convert legacy patches/<name>/ recipes into categorized *.patch.json (schema: 3) files",
		RunE: func(cmd *cobra.Command, args []string) error {
			names := args
			if len(names) == 0 {
				var err error
				names, err = schema3.LegacyRecipeNames(top)
				if err != nil {
					return err
				}
			}
			skipSet := map[string]bool{}
			for _, s := range skip {
				skipSet[s] = true
			}
			count := 0
			for _, name := range names {
				if skipSet[name] {
					continue
				}
				p, cat, err := schema3.ConvertLegacyRecipe(top, name)
				if err != nil {
					return &mk.Refused{Why: err.Error()}
				}
				dest := filepath.Join(top, "patches", cat, p.ID+".patch.json")
				if write {
					if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
						return err
					}
					raw, err := json.MarshalIndent(p, "", "  ")
					if err != nil {
						return err
					}
					raw = append(raw, '\n')
					if err := os.WriteFile(dest, raw, 0o644); err != nil {
						return err
					}
				}
				d, err := p.ContentDigest()
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%-10s %-38s %-12s edits=%-2d installs=%-2d late=%-2d %s\n",
					cat, p.ID, p.Status, len(p.Edit), len(p.Install), len(p.Late), d[:12])
				count++
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ok: migrated %d legacy recipe(s) to schema 3\n", count)
			return nil
		},
	}
	cmd.Flags().StringVar(&top, "top", ".", "repository root containing patches/")
	cmd.Flags().BoolVar(&write, "write", false, "write generated *.patch.json files under patches/<category>/")
	cmd.Flags().StringSliceVar(&skip, "skip", nil, "legacy recipe names to skip (e.g. already hand-authored)")
	return cmd
}
