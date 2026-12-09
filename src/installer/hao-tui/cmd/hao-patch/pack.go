package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
)

// item is one patch of a list for pack. Exactly one of Spec, Target and File says what it is:
//
//	spec    an edit spec (format 1 or 2) with its real Input, or a format 2 late change
//	target  the file to make, from Sources ("NAME=FILE", in order): a splice found by itself
//	file    "NAME=FILE": the output is that whole file
type item struct {
	Recipe string   `json:"recipe"`
	Mode   string   `json:"mode"`
	Owner  string   `json:"owner"`
	Flags  []string `json:"flags"`

	Spec         string `json:"spec"`
	Input        string `json:"input"`
	Entitlements string `json:"entitlements"`
	Follows      string `json:"follows"` // late: sha256 of the file the function follows, when known

	Path     string   `json:"path"`
	Target   string   `json:"target"`
	Sources  []string `json:"sources"`
	Replaces string   `json:"replaces"`
	Reason   struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	} `json:"reason"`
	Holds    string `json:"holds"`
	HoldsWhy string `json:"holds_why"`

	File string `json:"file"`
}

func packCmd() *cobra.Command {
	var scope, out string
	cmd := &cobra.Command{Use: "pack LIST.json", Short: "make one pack from a list of specs, files and targets", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			began := time.Now()
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var items []item
			dec := json.NewDecoder(bytesReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&items); err != nil {
				return usage("%s is not a list of patches: %v", args[0], err)
			}
			b, err := mk.NewBuilder(scope)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			var closers []func() error
			defer func() {
				for _, c := range closers {
					c()
				}
			}()
			mapped := func(path string) ([]byte, error) {
				data, done, err := mk.MapFile(path)
				if err == nil {
					closers = append(closers, done)
				}
				return data, err
			}
			for n, it := range items {
				attr := mk.Attributes{Mode: it.Mode, Owner: it.Owner, Flags: it.Flags}
				if attr.Mode == "" {
					attr.Mode = "0644"
				}
				if attr.Owner == "" {
					attr.Owner = "root:wheel"
				}
				var p mk.Patch
				switch {
				case it.Spec != "":
					text, err := os.ReadFile(it.Spec)
					if err != nil {
						return err
					}
					spec, err := mk.ReadSpec(text)
					if err != nil {
						return fmt.Errorf("%s: %w", it.Spec, err)
					}
					if spec.Kind == patch.KindLate {
						if p, err = mk.LateFromSpec(it.Recipe, spec, it.Follows, attr); err != nil {
							return err
						}
						break
					}
					input, err := mapped(it.Input)
					if err != nil {
						return err
					}
					var ents []byte
					if it.Entitlements != "" {
						if ents, err = os.ReadFile(it.Entitlements); err != nil {
							return err
						}
					}
					res, err := mk.FromSpec(ctx, it.Recipe, spec, input, ents, attr)
					if err != nil {
						return fmt.Errorf("%s: %w", it.Spec, err)
					}
					p = res.Patch
				case it.Target != "":
					named, err := pairs(it.Sources, "a source")
					if err != nil {
						return err
					}
					p = mk.Patch{Recipe: it.Recipe, Path: it.Path, Kind: patch.KindSplice, Input: it.Replaces, Mode: attr.Mode, Owner: attr.Owner, Flags: attr.Flags,
						Reasons: []mk.Reason{{ID: it.Reason.ID, Text: it.Reason.Text}}, Holds: it.Holds, HoldsWhy: it.HoldsWhy}
					var maps [][]byte
					for _, s := range named {
						data, err := mapped(s[1])
						if err != nil {
							return err
						}
						maps = append(maps, data)
						p.Sources = append(p.Sources, mk.Bytes(s[0], data))
					}
					target, err := mapped(it.Target)
					if err != nil {
						return err
					}
					p.Target = mk.Bytes("output", target)
					if p.Pieces, err = mk.Diff(ctx, maps, target, mk.DiffOptions{}); err != nil {
						return err
					}
				case it.File != "":
					named, err := pairs([]string{it.File}, "file")
					if err != nil {
						return err
					}
					data, err := mapped(named[0][1])
					if err != nil {
						return err
					}
					if p, err = mk.WholeFile(it.Recipe, it.Path, mk.Bytes(named[0][0], data), it.Replaces, mk.Reason{ID: it.Reason.ID, Text: it.Reason.Text}, attr); err != nil {
						return err
					}
				default:
					return usage("patch %d of the list has no spec, target or file", n)
				}
				e, err := b.Add(ctx, p)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%-6s %s: %s  copied %d  inserted %d\n", e.Kind, e.Recipe, e.Path, e.Copied, e.Inserted)
			}
			sum, size, err := writePack(b, out)
			if err != nil {
				return err
			}
			var copied, inserted int64
			for _, e := range b.Index().Patches {
				copied, inserted = copied+e.Copied, inserted+e.Inserted
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s pack, %d patches, %d bytes, sha256 %s\n  copied from sources %d bytes, inserted %d bytes; %.1f s, peak memory %d MB\n",
				out, scope, len(items), size, sum, copied, inserted, time.Since(began).Seconds(), peakMemory()>>20)
			return nil
		}}
	cmd.Flags().StringVar(&scope, "scope", patch.ScopeLocal, "release (refuses bytes derived from a source's code) or local")
	cmd.Flags().StringVar(&out, "out", "", "the pack to write")
	_ = cmd.MarkFlagRequired("out")
	return cmd
}
