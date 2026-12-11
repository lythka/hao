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

	"github.com/lythka/hao/internal/plan/release"
	mk "github.com/lythka/hao/internal/engine/make"
	"github.com/lythka/hao/internal/image/kit"
)

func releaseCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release",
		Short: "manage per-row release/inputs/*.json manifests, 4-bundle plans, and release cuts",
	}
	cmd.AddCommand(releaseInputsCmd(), releasePlanCmd(), releaseCutCmd())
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

func releaseCutCmd() *cobra.Command {
	var top, assembly, tag, commit, stageDir, signKey string
	var allowMissing, asJSON bool
	cmd := &cobra.Command{
		Use:   "cut",
		Short: "validate assembly row closure and cut/stage a release in Go (single source of truth with kit)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var required []string
			if assembly != "" {
				asmPath := assembly
				if !filepath.IsAbs(asmPath) {
					asmPath = filepath.Join(top, "release", "assemblies", strings.TrimSuffix(asmPath, ".json")+".json")
				}
				var err error
				required, err = kit.RequiredRows(cmd.Context(), top, asmPath)
				if err != nil {
					return &mk.Refused{Why: err.Error()}
				}
			}
			cacheReqsDir := filepath.Join(top, "release", "cache-requests")
			var cacheRefs []release.CacheRequestRef
			if entries, err := os.ReadDir(cacheReqsDir); err == nil {
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
						continue
					}
					raw, err := os.ReadFile(filepath.Join(cacheReqsDir, e.Name()))
					if err != nil {
						return err
					}
					sum := sha256.Sum256(raw)
					cacheRefs = append(cacheRefs, release.CacheRequestRef{
						Kind:   strings.TrimSuffix(e.Name(), ".json"),
						Path:   filepath.ToSlash(filepath.Join("release", "cache-requests", e.Name())),
						SHA256: hex.EncodeToString(sum[:]),
					})
				}
			}
			res, err := release.Cut(cmd.Context(), release.CutOptions{
				Top:          top,
				Tag:          tag,
				Commit:       commit,
				Assembly:     assembly,
				RequiredRows: required,
				CacheReqs:    cacheRefs,
				StageDir:     stageDir,
				SignKey:      signKey,
				AllowMissing: allowMissing,
			})
			if err != nil {
				return &mk.Refused{Why: err.Error()}
			}
			if asJSON {
				raw, _ := json.MarshalIndent(res, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "ok: cut %s (required_rows=%d bundles=%d made_on_mac=%d downloads=%d staged=%d signed=%v)\n",
				res.Manifest.Tag, res.RequiredRows, len(res.Manifest.Bundles),
				len(res.Manifest.MadeOnMac), len(res.Manifest.Downloads), len(res.StagedFiles), res.Signed)
			if len(res.MissingFiles) > 0 {
				fmt.Fprintf(w, "warn: %d missing store payload(s): %s\n", len(res.MissingFiles), strings.Join(res.MissingFiles, ", "))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&top, "top", ".", "repository root")
	f.StringVar(&assembly, "assembly", "", "assembly name or path (validates exact kit.RequiredRows closure)")
	f.StringVar(&tag, "version", "v0.1.0", "release version tag (e.g. v0.1.0-beta.1)")
	f.StringVar(&commit, "commit", "", "git commit SHA")
	f.StringVar(&stageDir, "stage", "", "output directory for staged bundles, release.json, and SHA256SUMS")
	f.StringVar(&signKey, "sign-key", "", "OpenSSH Ed25519 private key path to sign release.json and SHA256SUMS")
	f.BoolVar(&allowMissing, "allow-missing", false, "allow staging when some ours payloads are absent from store/")
	f.BoolVar(&asJSON, "json", false, "output JSON summary")
	return cmd
}
