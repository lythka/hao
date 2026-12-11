package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lythka/hao/internal/core/release"
	mk "github.com/lythka/hao/internal/engine/make"
)

func releaseCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release",
		Short: "manage per-row release/inputs/*.json manifests and 4-bundle release plans",
	}
	cmd.AddCommand(releaseInputsCmd(), releasePlanCmd())
	return cmd
}

func releaseInputsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "inputs",
		Short: "check, list, and migrate per-row release/inputs/*.json manifests",
	}
	cmd.AddCommand(releaseInputsCheckCmd(), releaseInputsMigrateCmd())
	return cmd
}

func releaseInputsCheckCmd() *cobra.Command {
	var dir string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check",
		Short: "validate all release/inputs/*.json files",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rows, err := release.DiscoverInputs(dir)
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			if asJSON {
				raw, _ := json.MarshalIndent(rows, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			counts := map[string]int{}
			for _, r := range rows {
				counts[r.Class]++
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ok: %d input rows valid (ours=%d made-on-mac=%d download=%d harvested=%d private-input=%d dev-local=%d pending=%d in-checkout=%d)\n",
				len(rows),
				counts[release.ClassOurs],
				counts[release.ClassMadeOnMac],
				counts[release.ClassDownload],
				counts[release.ClassHarvested],
				counts[release.ClassPrivateInput],
				counts[release.ClassDevLocal],
				counts[release.ClassPending],
				counts[release.ClassInCheckout],
			)
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "release/inputs", "directory containing per-row *.json manifests")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func releaseInputsMigrateCmd() *cobra.Command {
	var top string
	var write bool
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "consolidate release/release-classes.json + release/inputs/* + release/build/outputs.lock into release/inputs/<name>.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rows, err := release.MigrateLegacyInputs(top)
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			outDir := filepath.Join(top, "release", "inputs")
			if write {
				if err := os.MkdirAll(outDir, 0o755); err != nil {
					return err
				}
			}
			for _, r := range rows {
				if write {
					raw, err := json.MarshalIndent(r, "", "  ")
					if err != nil {
						return err
					}
					raw = append(raw, '\n')
					if err := os.WriteFile(filepath.Join(outDir, r.Name+".json"), raw, 0o644); err != nil {
						return err
					}
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ok: migrated %d input rows -> %s\n", len(rows), outDir)
			return nil
		},
	}
	cmd.Flags().StringVar(&top, "top", ".", "repository root")
	cmd.Flags().BoolVar(&write, "write", false, "write release/inputs/<name>.json files")
	return cmd
}

func releasePlanCmd() *cobra.Command {
	var inputsDir, cacheReqsDir, tag, commit string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "plan the 4 universal release bundles + made-on-mac + downloads (schema: 2)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rows, err := release.DiscoverInputs(inputsDir)
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			var cacheRefs []release.CacheRequestRef
			if entries, err := os.ReadDir(cacheReqsDir); err == nil {
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
						continue
					}
					kind := strings.TrimSuffix(e.Name(), ".json")
					full := filepath.Join(cacheReqsDir, e.Name())
					raw, err := os.ReadFile(full)
					if err != nil {
						return err
					}
					sum := sha256.Sum256(raw)
					cacheRefs = append(cacheRefs, release.CacheRequestRef{
						Kind:   kind,
						Path:   filepath.ToSlash(filepath.Join("release", "cache-requests", e.Name())),
						SHA256: hex.EncodeToString(sum[:]),
					})
				}
			}
			plan, err := release.PlanRelease(tag, commit, rows, cacheRefs)
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			if asJSON {
				raw, _ := json.MarshalIndent(plan, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "release %s (schema %d)\n", plan.Tag, plan.Schema)
			for _, b := range plan.Bundles {
				fmt.Fprintf(w, "  bundle %-18s %-34s rows=%d\n", b.Name, b.Filename, len(b.Rows))
			}
			fmt.Fprintf(w, "  made_on_mac=%d  downloads=%d  cache_requests=%d  harvested_assets=0\n",
				len(plan.MadeOnMac), len(plan.Downloads), len(plan.CacheRequests))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&inputsDir, "inputs", "release/inputs", "directory containing per-row *.json manifests")
	f.StringVar(&cacheReqsDir, "cache-requests", "release/cache-requests", "directory containing declarative cache request lists")
	f.StringVar(&tag, "tag", "v0.1.0", "release tag (e.g. v0.1.0)")
	f.StringVar(&commit, "commit", "", "git commit SHA")
	f.BoolVar(&asJSON, "json", false, "output release.json (schema 2)")
	return cmd
}
