package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/plan/trust"
	"github.com/spf13/cobra"
)

func definitionsIndexCmd() *cobra.Command {
	var top, current, base string
	cmd := &cobra.Command{Use: "definitions-index OUT FILE.haodefs...", Short: "Prepare a runtime definitions index for signing", Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if base == "" {
				raw, err := os.ReadFile(filepath.Join(top, "release/data/host.json"))
				if err != nil {
					return err
				}
				var host struct {
					URL string `json:"definitions_index"`
				}
				if err := json.Unmarshal(raw, &host); err != nil {
					return err
				}
				base, _, _ = strings.Cut(host.URL, "/definitions.json")
			}
			base = strings.TrimRight(base, "/")
			fresh, err := trust.WriteDefinitionsIndex(top, args[0], args[1:], current, base)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Prepared %s with %d new files for %s\n", filepath.Join(args[0], "definitions.json"), len(fresh), base)
			fmt.Fprintf(cmd.OutOrStdout(), "Sign in the output directory with ssh-keygen -Y sign -f KEY -n %s %s\n", trust.NamespaceDefinitions, strings.Join(append([]string{"definitions.json"}, fresh...), " "))
			return nil
		}}
	cmd.Flags().StringVar(&top, "top", ".", "hao checkout")
	cmd.Flags().StringVar(&current, "index", "", "existing definitions.json (checks adjacent .sig if present)")
	cmd.Flags().StringVar(&base, "url-base", "", "HTTPS folder for the published definitions")
	return cmd
}
