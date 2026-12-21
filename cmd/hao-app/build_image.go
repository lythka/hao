package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lythka/hao/plan/job"
	"github.com/lythka/hao/plan/jobs"
	"github.com/lythka/hao/plan/sys"
	"github.com/lythka/hao/screens/tui"
)

func (f *flags) buildImageCommand() *cobra.Command {
	var name, model, profile, target, gpuMode, toDir, kitDir, volgroup, baseCache, logFmt, checkout string
	var dryRun, quiet, verbose bool

	cmd := &cobra.Command{
		Use:          "build-image",
		Short:        "build a macOS 27 image bundle in Go (work/assemble + work/bundle)",
		SilenceUsage: true,
		Args:         cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if gpuMode != "" && gpuMode != "dgpu" && gpuMode != "igpu" {
				exitCode = exitUsage
				return fmt.Errorf("unsupported --gpu mode %q (expected dgpu or igpu)", gpuMode)
			}
			if gpuMode != "" {
				_ = os.Setenv("HAO_GPU_MODE", gpuMode)
			}
			if logFmt != "" && logFmt != "plain" && logFmt != "json" {
				exitCode = exitUsage
				return fmt.Errorf("unsupported --log format %q (expected plain or json)", logFmt)
			}
			plainOpts := tui.PlainOptions{Quiet: quiet, Verbose: verbose, JSON: logFmt == "json"}
			if checkout != "" || f.assembly != "" {
				return f.buildFromCheckout(cmd, cmp.Or(checkout, f.top), f.assembly, name, toDir, volgroup, baseCache, dryRun, plainOpts)
			}
			a, err := f.app()
			if err != nil {
				return err
			}
			defer a.close()

			mac := chooseImageMacInTree(a.maker.hao.Top, a.maker.Macs(), model, profile, target)
			if mac.Model == "" {
				exitCode = exitUsage
				return errors.New("say which Mac the image is for with --model, --profile, or --target (e.g. --model MacBookPro9,2 or --profile generic)")
			}
			o, err := a.maker.hao.Order(cmd.Context(), mac)
			if err != nil {
				exitCode = exitRefused
				return err
			}
			if name == "" {
				have, _ := a.tools.List(cmd.Context())
				name = a.tools.Suggest(have, mac)
			}
			parent := toDir
			if parent == "" {
				parent = filepath.Join(a.tools.home, "hao-images")
			}
			outDir := filepath.Join(parent, name)
			plan := o.ImagePlan(name, kitDir != "")
			if dryRun {
				w := cmd.OutOrStdout()
				fmt.Fprintf(w, "Plan: %s -> %s (%s)\n", plan.Title, outDir, o.Model())
				for _, s := range plan.Steps {
					fmt.Fprintf(w, "  - [%s] %s\n", s.ID, s.Name)
				}
				return nil
			}
			task := tui.Task{
				Plan:   plan,
				Leaves: func(*jobs.Board) string { return "Nothing on any disk was changed." },
				Done:   tui.Result{Title: "Image built", Facts: []engine.Row{{Label: "Bundle", Value: outDir}}},
				Work: o.BuildImage(installer.ImageOptions{
					Name:         name,
					OutDir:       outDir,
					KitDir:       kitDir,
					VolGroup:     volgroup,
					BaseCacheDir: baseCache,
				}),
			}
			out := tui.PlainWithOptions(cmd.Context(), cmd.OutOrStdout(), task, plainOpts)
			exitCode = code(out)
			return nil
		},
	}

	fl := cmd.Flags()
	fl.StringVar(&name, "name", "", "bundle folder name (default generated from model and build)")
	fl.StringVar(&model, "model", "", "Mac model identifier (e.g. MacBookPro9,2)")
	fl.StringVar(&profile, "profile", "", "image profile name (e.g. generic)")
	fl.StringVar(&target, "target", "", "target shorthand (e.g. mbp92, mbp82, or generic)")
	fl.StringVar(&gpuMode, "gpu", "", "dual-GPU Macs (e.g. MacBookPro8,2): lock exclusively to dgpu or igpu")
	fl.StringVar(&toDir, "to", "", "folder where the bundle is created (default: hao-images in your home folder)")
	fl.StringVar(&kitDir, "kit", "", "pre-staged kit folder (skips downloads and kit staging)")
	fl.StringVar(&volgroup, "volgroup", "", "path to volgroup helper")
	fl.StringVar(&baseCache, "base-cache", "", "content-addressed APFS base-image cache folder (or HAO_BASE_IMAGE_CACHE; 'off' disables)")
	fl.StringVar(&checkout, "checkout", "", "build from this hao checkout's own files, with no release; --assembly NAME says what")
	fl.BoolVar(&dryRun, "dry-run", false, "show the build plan without building")
	fl.BoolVar(&quiet, "quiet", false, "less output")
	fl.BoolVarP(&verbose, "verbose", "v", false, "extra output")
	fl.StringVar(&logFmt, "log", "", "output format")
	return cmd
}

func chooseImageMac(choices []engine.Choice, model, profile, target string) engine.Choice {
	return chooseImageMacInTree("", choices, model, profile, target)
}

func chooseImageMacInTree(top string, choices []engine.Choice, model, profile, target string) engine.Choice {
	if target != "" && model == "" && profile == "" {
		low := strings.ToLower(target)
		switch low {
		case "generic":
			profile = "generic"
		case "mbp92":
			model = "MacBookPro9,2"
		default:
			if resolvedModel, isGeneric := lookupTargetShorthand(top, low); isGeneric {
				profile = low
			} else if resolvedModel != "" {
				model = resolvedModel
			} else {
				model = target
			}
		}
	}
	if profile != "" {
		return engine.Choice{Kind: "generic", Model: profile, Label: profile}
	}
	if model == "" {
		return engine.Choice{}
	}
	for _, c := range choices {
		if c.Model == model {
			return c
		}
	}
	return engine.Choice{Kind: "other", Model: model, Label: model}
}

func lookupTargetShorthand(top, target string) (model string, generic bool) {
	if top == "" || target == "" || strings.ContainsAny(target, "/\\") || target == "." || target == ".." {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(top, "release", "targets", target+".json"))
	if err != nil {
		return "", false
	}
	var doc struct {
		Model   string `json:"model"`
		Generic bool   `json:"generic"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", false
	}
	return doc.Model, doc.Generic
}

// buildFromCheckout builds ASSEMBLY from the checkout TOP's own files: no release, no download (installer.CheckoutOrder).
func (f *flags) buildFromCheckout(cmd *cobra.Command, top, assembly, name, toDir, volgroup, baseCache string, dryRun bool, plainOpts tui.PlainOptions) error {
	if assembly == "" {
		exitCode = exitUsage
		return errors.New("say which profile to build with --assembly NAME (a file of profiles/, without .json)")
	}
	if top == "" {
		top = findTop()
	}
	top, err := filepath.Abs(top)
	if err == nil {
		top, err = filepath.EvalSymlinks(top)
	}
	if err != nil || !isHaoTop(top) {
		exitCode = exitUsage
		return fmt.Errorf("%s is not a hao checkout", top)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	h := installer.Hao{Top: top, Host: engine.System{}, Logs: cmp.Or(os.Getenv("HAO_LOGS"), filepath.Join(home, "Library", "Logs", "hao"))}
	o, err := h.CheckoutOrder(assembly)
	if err != nil {
		exitCode = exitRefused
		return err
	}
	if name == "" {
		name = engine.UniqueImageName(engine.SuggestImageName(false, o.Model(), o.Release.GoldenBuild), func(n string) bool {
			_, err := os.Lstat(filepath.Join(cmp.Or(toDir, filepath.Join(home, "hao-images")), n))
			return err == nil
		})
	}
	outDir := filepath.Join(cmp.Or(toDir, filepath.Join(home, "hao-images")), name)
	plan := o.ImagePlan(name, false)
	if dryRun {
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Plan: %s -> %s (%s, %s from %s)\n", plan.Title, outDir, o.Model(), assembly, engine.Tilde(top))
		for _, s := range plan.Steps {
			fmt.Fprintf(w, "  - [%s] %s\n", s.ID, s.Name)
		}
		return nil
	}
	task := tui.Task{
		Plan:   plan,
		Leaves: func(*jobs.Board) string { return "Nothing on any disk was changed." },
		Done:   tui.Result{Title: "Image built", Facts: []engine.Row{{Label: "Bundle", Value: outDir}}},
		Work: o.BuildImage(installer.ImageOptions{
			Name:         name,
			OutDir:       outDir,
			VolGroup:     volgroup,
			BaseCacheDir: baseCache,
		}),
	}
	exitCode = code(tui.PlainWithOptions(cmd.Context(), cmd.OutOrStdout(), task, plainOpts))
	return nil
}
