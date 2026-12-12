package main

import (
	"os"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	root "github.com/lythka/hao/disk/priv"
	"github.com/spf13/cobra"
)

func recoveryOverlaysCmd() *cobra.Command {
	return &cobra.Command{Use: "recovery-overlays MOUNT OVERLAY...", Short: "Install packs on an offline Recovery tree", Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return root.InstallRecoveryOverlays(cmd.Context(), args[0], args[1:])
		}}
}

func earlyKextsCmd() *cobra.Command {
	return &cobra.Command{Use: "early-kexts SYSTEM ESP ROOTS_FILE", Short: "Stage early drivers on an offline EFI partition", Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			sys, err := os.OpenRoot(args[0])
			if err != nil {
				return err
			}
			defer sys.Close()
			esp, err := os.OpenRoot(args[1])
			if err != nil {
				return err
			}
			defer esp.Close()
			roots, err := os.ReadFile(args[2])
			if err != nil {
				return err
			}
			recipe := artifact.NewMapView("recipe", map[string]artifact.MapFile{"src/early-kexts.txt": {Data: roots}})
			_, err = producer.Default().Run(cmd.Context(), producer.OpOpenCoreEarlyKexts, producer.Request{
				Settings: producer.HookContext{SystemRoot: sys, ESPRoot: esp},
				Views:    map[string]artifact.View{"recipe": recipe},
			})
			return err
		}}
}
