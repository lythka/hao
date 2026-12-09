package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/report"
)

func (f *flags) reportCommand() *cobra.Command {
	var outPath, logFmt string
	var quiet, verbose bool

	cmd := &cobra.Command{
		Use:          "report",
		Short:        "one file with what a developer needs, for a GitHub issue",
		SilenceUsage: true,
		Args:         cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			top := f.resolveTopForKit("")
			text := report.Collect(cmd.Context(), report.Options{
				Top:  top,
				Host: engine.System{},
			})
			dest := outPath
			numbered := false
			if dest == "" {
				dest = "hao-report-" + time.Now().Format("20060102-150405") + ".txt"
				numbered = true
			}
			written, err := report.Write(dest, text, numbered)
			if err != nil {
				exitCode = exitFailed
				return fmt.Errorf("the report could not be written: %w", err)
			}
			if strings.EqualFold(logFmt, "json") {
				b, _ := json.Marshal(map[string]any{"ev": "report", "path": written})
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return nil
			}
			if !quiet {
				fmt.Fprintf(cmd.OutOrStdout(), "Report written to %s\nRead it before sharing; identifying fields were scrubbed.\n", written)
			}
			_ = verbose
			return nil
		},
	}

	fl := cmd.Flags()
	fl.StringVar(&outPath, "output", "", "destination path for the report")
	fl.BoolVar(&quiet, "quiet", false, "less output")
	fl.BoolVarP(&verbose, "verbose", "v", false, "extra output")
	fl.StringVar(&logFmt, "log", "", "output format (json)")
	return cmd
}
