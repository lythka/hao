package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lythka/hao/internal/engine/delta"
	mk "github.com/lythka/hao/internal/engine/make"
)

func deltaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delta",
		Short: "snapshot stock manifests, inspect, diff, and verify 7-part delta.json files",
	}
	cmd.AddCommand(deltaSnapshotCmd(), deltaVerifyCmd(), deltaInspectCmd(), deltaDiffCmd())
	return cmd
}

func deltaSnapshotCmd() *cobra.Command {
	var part, osBuild, rootDir, outPath string
	var ignore []string
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "capture a deterministic stock.json manifest of a part root",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !delta.ValidPart(delta.Part(part)) {
				return usage("unknown --part %q (want one of: system, kernel, cryptex, data, preboot, recovery, efi)", part)
			}
			if rootDir == "" || outPath == "" {
				return usage("--root and --out are required")
			}
			ig := delta.DefaultIgnorePrefixes
			if len(ignore) > 0 {
				ig = append(append([]string{}, ig...), ignore...)
			}
			m, err := delta.SnapshotRoot(cmd.Context(), delta.Part(part), osBuild, rootDir, ig)
			if err != nil {
				return err
			}
			if err := m.WriteStockFile(outPath); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ok: %s stock snapshot (%d entries, digest %s) -> %s\n", m.Part, len(m.Entries), m.Digest[:12], outPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&part, "part", "", "part name (system, kernel, cryptex, data, preboot, recovery, efi)")
	cmd.Flags().StringVar(&osBuild, "os-build", "", "macOS build identifier (e.g. 26B131)")
	cmd.Flags().StringVar(&rootDir, "root", "", "root directory to snapshot")
	cmd.Flags().StringVar(&outPath, "out", "", "output stock.json path")
	cmd.Flags().StringSliceVar(&ignore, "ignore", nil, "additional relative prefixes to ignore")
	return cmd
}

func deltaVerifyCmd() *cobra.Command {
	var stockPath, rootDir, deltaPath string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "verify Zero Unexplained Diffs From Stock on a part root against stock.json and delta.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if stockPath == "" || rootDir == "" || deltaPath == "" {
				return usage("--stock, --root, and --delta are required")
			}
			stock, err := delta.ReadStockFile(stockPath)
			if err != nil {
				return err
			}
			d, err := delta.ReadFile(deltaPath)
			if err != nil {
				return err
			}
			rep, vErr := delta.VerifyRoot(cmd.Context(), stock, rootDir, delta.DefaultIgnorePrefixes, d)
			if asJSON && rep != nil {
				raw, _ := json.MarshalIndent(rep, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			}
			if vErr != nil {
				return &mk.Refused{Why: vErr.Error()}
			}
			if !asJSON {
				c := rep.Declared
				fmt.Fprintf(cmd.OutOrStdout(), "ok: part %s verified (0 unexplained diffs; +%d ~%d !%d -%d across %d files)\n",
					rep.Part, c.Added, c.Modified, c.Replaced, c.Removed, rep.ActualFiles)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&stockPath, "stock", "", "pristine stock.json path")
	cmd.Flags().StringVar(&rootDir, "root", "", "actual assembled part directory")
	cmd.Flags().StringVar(&deltaPath, "delta", "", "part delta.json path")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit full checkpoint report as JSON")
	return cmd
}

func deltaInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "inspect DELTA.json",
		Short: "summarize and list every entry in a part delta.json",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := delta.ReadFile(args[0])
			if err != nil {
				return err
			}
			if asJSON {
				raw, err := d.MarshalJSONIndent()
				if err != nil {
					return err
				}
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			c := d.Summary()
			fmt.Fprintf(cmd.OutOrStdout(), "part: %s  os: %s  donor: %s  target: %s  digest: %s\n",
				d.Part, d.OSBuild, d.DonorBuild, d.Target, d.Digest[:min(12, len(d.Digest))])
			fmt.Fprintf(cmd.OutOrStdout(), "entries: %d (+%d added, ~%d modified, !%d replaced, -%d removed)\n",
				c.Total, c.Added, c.Modified, c.Replaced, c.Removed)
			for _, e := range d.Entries {
				extra := e.Patch
				if len(e.Ops) > 0 {
					extra += " [" + strings.Join(e.Ops, ", ") + "]"
				}
				if e.Status != "" && e.Status != delta.StatusTested {
					extra += " (" + string(e.Status) + ")"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "  %-8s %s  (%s)\n", e.Verb, e.Path, extra)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print canonical JSON")
	return cmd
}

func deltaDiffCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "diff A.delta.json B.delta.json",
		Short: "compare two delta.json files",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := delta.ReadFile(args[0])
			if err != nil {
				return err
			}
			b, err := delta.ReadFile(args[1])
			if err != nil {
				return err
			}
			diff := delta.Diff(a, b)
			if asJSON {
				raw, _ := json.MarshalIndent(diff, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			if diff.Equal() {
				fmt.Fprintf(cmd.OutOrStdout(), "equal (%d entries)\n", diff.SameCount)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "diff part %s: %d same, %d only-a, %d only-b, %d changed\n",
				diff.Part, diff.SameCount, len(diff.OnlyA), len(diff.OnlyB), len(diff.Changed))
			for _, e := range diff.OnlyA {
				fmt.Fprintf(cmd.OutOrStdout(), "  - %-8s %s (%s)\n", e.Verb, e.Path, e.Patch)
			}
			for _, e := range diff.OnlyB {
				fmt.Fprintf(cmd.OutOrStdout(), "  + %-8s %s (%s)\n", e.Verb, e.Path, e.Patch)
			}
			for _, c := range diff.Changed {
				fmt.Fprintf(cmd.OutOrStdout(), "  ~ %s (%s -> %s)\n", c.Path, c.Before.Verb, c.After.Verb)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit diff as JSON")
	return cmd
}
