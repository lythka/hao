package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/lythka/hao/internal/ui/targetcli"
	"github.com/lythka/hao/internal/plan/trust"
)

func (f *flags) statusCommand() *cobra.Command {
	var logFmt, stateDir string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "show read-only status of hao, macOS, SIP, delta parts, AOT caches, and definitions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := targetcli.GatherStatus(cmd.Context(), targetcli.StatusOptions{
				StateDir: stateDir,
			})
			return targetcli.FormatStatus(cmd.OutOrStdout(), info, logFmt == "json")
		},
	}
	cmd.Flags().StringVar(&logFmt, "log", "", "output format (json for a single JSON status event)")
	cmd.Flags().StringVar(&stateDir, "state", "", "override state directory (default /private/var/db/hao)")
	return cmd
}

func (f *flags) aotCommand() *cobra.Command {
	var status, background, clear, asJSON bool
	var cacheDir string
	cmd := &cobra.Command{
		Use:   "aot",
		Short: "build, check, or clear hao-runtime ahead-of-time caches",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := targetcli.RunAOT(cmd.Context(), targetcli.AOTOptions{
				Status:     status,
				Background: background,
				Clear:      clear,
				CacheDir:   cacheDir,
				EUID:       os.Geteuid(),
			}, func() *os.File {
				if asJSON {
					return nil
				}
				return os.Stdout
			}())
			if err != nil {
				if errors.Is(err, targetcli.ErrNeedRoot) || errors.Is(err, targetcli.ErrNoRuntime) {
					exitCode = exitRefused
				} else {
					exitCode = exitFailed
				}
				return err
			}
			if asJSON {
				raw, _ := json.Marshal(res)
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&status, "status", false, "check AOT cache validity and start-up job state")
	cmd.Flags().BoolVar(&background, "background", false, "build caches detached at background priority (needs root)")
	cmd.Flags().BoolVar(&clear, "clear", false, "remove AOT caches and auto-aot marker (needs root)")
	cmd.Flags().StringVar(&cacheDir, "cache-dir", "", "override AOT cache directory (default /private/var/db/hao)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON summary")
	return cmd
}

func (f *flags) runCommand() *cobra.Command {
	var verbose int
	var interp, stats, allowUnsigned bool
	cmd := &cobra.Command{
		Use:   "run PROGRAM [ARGS...]",
		Short: "start an ARM64 program through hao-runtime with diagnostic switches",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := targetcli.ExecRun(targetcli.RunOptions{
				Verbose:       verbose,
				Interp:        interp,
				Stats:         stats,
				AllowUnsigned: allowUnsigned,
				EUID:          os.Geteuid(),
			}, args[0], args[1:], func(msg string) {
				fmt.Fprintln(cmd.ErrOrStderr(), "hao run:", msg)
			})
			if err != nil {
				if errors.Is(err, targetcli.ErrNoRuntime) {
					exitCode = exitRefused
				} else {
					exitCode = exitFailed
				}
				return err
			}
			return nil
		},
	}
	cmd.Flags().CountVarP(&verbose, "verbose", "v", "diagnostic logging (-v or -vv; dropped under sudo)")
	cmd.Flags().BoolVar(&interp, "interp", false, "run under interpreter instead of JIT")
	cmd.Flags().BoolVar(&stats, "stats", false, "print runtime statistics")
	cmd.Flags().BoolVar(&allowUnsigned, "allow-unsigned", false, "allow unsigned ARM64 binary")
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func (f *flags) verifyCommand() *cobra.Command {
	var rootDir, stateDir, logFmt string
	cmd := &cobra.Command{
		Use:   "verify [MANIFEST...]",
		Short: "verify installed files against 7-part delta.json ledgers or pack manifests (read-only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := targetcli.VerifyRoot(cmd.Context(), targetcli.VerifyOptions{
				Root:     rootDir,
				StateDir: stateDir,
				Sources:  args,
			})
			if err != nil {
				exitCode = exitRefused
				return err
			}
			if logFmt == "json" {
				raw, _ := json.Marshal(res)
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			} else {
				w := cmd.OutOrStdout()
				fmt.Fprintf(w, "verify (%s): %d ok, %d seeded, %d problem(s)\n", res.Mode, res.OK, res.Seeded, len(res.Problems))
				for _, p := range res.Problems {
					fmt.Fprintf(w, "  [%s] %s (%s) %s\n", p.Problem, p.Path, p.Source, p.Detail)
				}
			}
			if len(res.Problems) > 0 {
				exitCode = exitFailed
				return fmt.Errorf("%d verification problem(s) found", len(res.Problems))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&rootDir, "root", "/", "installed macOS root to verify")
	cmd.Flags().StringVar(&stateDir, "state", "", "override state directory (default <root>/private/var/db/hao)")
	cmd.Flags().StringVar(&logFmt, "log", "", "output format (json)")
	return cmd
}

func (f *flags) updateCommand() *cobra.Command {
	var defsDir, baseDir, build string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "show active, previous, and baseline runtime definitions (.haodefs) without modifying the Mac",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if build == "" {
				build, _ = targetcli.SystemRunner(cmd.Context(), "sw_vers", "-buildVersion")
			}
			st := targetcli.InspectDefs(defsDir, baseDir, build)
			if asJSON {
				raw, _ := json.Marshal(st)
				fmt.Fprintln(cmd.OutOrStdout(), string(raw))
				return nil
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "build     %s\n", st.Build)
			if st.Active != nil {
				fmt.Fprintf(w, "active    %s (v%d, %s)\n", st.Active.CanonicalName(), st.Active.Version, st.Active.SHA256[:12])
			} else {
				fmt.Fprintln(w, "active    none")
			}
			if st.Previous != nil {
				fmt.Fprintf(w, "previous  %s (v%d, revertible)\n", st.Previous.CanonicalName(), st.Previous.Version)
			}
			if st.Baseline != nil {
				fmt.Fprintf(w, "baseline  %s (v%d)\n", st.Baseline.CanonicalName(), st.Baseline.Version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&defsDir, "defs-dir", "", "override definitions directory")
	cmd.Flags().StringVar(&baseDir, "baseline-dir", "", "override baseline definitions directory")
	cmd.Flags().StringVar(&build, "build", "", "override macOS build ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func (f *flags) upgradeCommand() *cobra.Command {
	var fromFile, sigFile, defsDir, build string
	var revert bool
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "install signed runtime definitions (--from FILE) or revert to previous (--revert)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var keys trust.Keys
			if !revert {
				topDir := f.top
				if topDir == "" {
					topDir = findTop()
				}
				tr, err := trust.Load(topDir)
				if err != nil {
					exitCode = exitRefused
					return err
				}
				keys = tr.Keys
			}
			if build == "" {
				build, _ = targetcli.SystemRunner(cmd.Context(), "sw_vers", "-buildVersion")
			}
			hdr, err := targetcli.InstallDefsFromFile(cmd.Context(), targetcli.UpgradeOptions{
				FromFile: fromFile,
				SigFile:  sigFile,
				Revert:   revert,
				DefsDir:  defsDir,
				OSBuild:  build,
				Keys:     keys,
				EUID:     os.Geteuid(),
			})
			if err != nil {
				if errors.Is(err, targetcli.ErrNeedRoot) {
					exitCode = exitRefused
				} else {
					exitCode = exitFailed
				}
				return err
			}
			if revert {
				if hdr != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "reverted definitions to %s (v%d)\n", hdr.CanonicalName(), hdr.Version)
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "reverted to baseline definitions on System volume")
				}
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "installed %s (v%d, sha256 %s)\n", hdr.CanonicalName(), hdr.Version, hdr.SHA256[:12])
			return nil
		},
	}
	cmd.Flags().StringVar(&fromFile, "from", "", "signed .haodefs file to install (expects FILE.sig)")
	cmd.Flags().StringVar(&sigFile, "sig", "", "override signature file path (default FILE.sig)")
	cmd.Flags().BoolVar(&revert, "revert", false, "restore previous definitions (or baseline)")
	cmd.Flags().StringVar(&defsDir, "defs-dir", "", "override definitions directory")
	cmd.Flags().StringVar(&build, "build", "", "override macOS build ID")
	return cmd
}
