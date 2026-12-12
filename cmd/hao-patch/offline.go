package main

import (
	"os"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	diskimg "github.com/lythka/hao/disk/image"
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
			sysView, err := diskimg.OpenReadOnlyView("system", args[0])
			if err != nil {
				return err
			}
			defer sysView.Close()
			espView, err := diskimg.OpenReadOnlyView("esp", args[1])
			if err != nil {
				return err
			}
			defer espView.Close()
			roots, err := os.ReadFile(args[2])
			if err != nil {
				return err
			}
			stageDir, err := os.MkdirTemp("", "hao-early-kexts-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(stageDir)
			recipe := artifact.NewMapView("recipe", map[string]artifact.MapFile{"src/early-kexts.txt": {Data: roots}})
			res, err := producer.Default().Run(cmd.Context(), producer.OpOpenCoreEarlyKexts, producer.Request{
				Views:    map[string]artifact.View{"system": sysView, "esp": espView, "recipe": recipe},
				StageDir: stageDir,
			})
			if err != nil {
				return err
			}
			return diskimg.ApplyDelta(cmd.Context(), stageDir, args[1], res.Delta, nil, "opencore-early-kexts")
		}}
}
