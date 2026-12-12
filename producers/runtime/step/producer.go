package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// EmbedCryptex reads launcher metadata from payloadDir and embeds launchers into cryptexName at mountDir.
func EmbedCryptex(payloadDir, cryptexName, mountDir string) (embedded, already int, err error) {
	l, err := ReadLaunchers(payloadDir)
	if err != nil {
		return 0, 0, err
	}
	return l.Embed(cryptexName, mountDir)
}

// Producers returns the stamped B2 Producers for runtime stub embedding and HaoExec stamping.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:         producer.OpRuntimeEmbed,
			Family:       "runtime",
			Package:      "producers/runtime/step",
			Reads:        []string{"system", "payload"},
			Writes:       []string{"system"},
			HookRecipes:  []string{"hao-runtime", "hao-runtime-fold", "hao-runtime-fold-catalog"},
			StageRecipes: []string{"hao-runtime", "hao-runtime-fold", "hao-runtime-fold-catalog"},
			ReadFromShare: map[string]string{
				"hao-runtime": "hao_runtime\n",
			},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("runtime.embed: expected HookContext, got %T", req.Settings)
			}
			payload := filepath.Join(hc.Folder, "inputs", strings.ReplaceAll(hc.Recipe, "-", "_"))
			installed, err := InstallFiles(ctx, req.Report, hc.SystemPath, payload)
			if err != nil {
				return producer.Result{}, err
			}
			done, err := Embed(ctx, req.Report, hc.SystemPath, payload)
			var lines []string
			if done.Line != "" {
				lines = append(lines, done.Line)
			}
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			seen := map[string]bool{}
			entries := make([]delta.Entry, 0, len(installed)+len(done.Modified)+len(done.Removed))
			addPath := func(p, reason string, verb delta.Verb) {
				p = strings.TrimPrefix(filepath.ToSlash(p), "/")
				if p == "" || seen[p] {
					return
				}
				seen[p] = true
				entries = append(entries, delta.Entry{Path: p, Verb: verb, Reason: reason})
			}
			for _, p := range installed {
				addPath(p, "hao runtime payload file", "")
			}
			for _, p := range done.Modified {
				addPath(p, "hao runtime x86_64 launcher stub", "")
			}
			for _, p := range done.Removed {
				addPath(p, "stale AOT cache removed by hao runtime", delta.VerbRemoved)
			}
			return producer.Result{
				Lines: lines,
				Delta: &delta.Delta{Part: delta.PartSystem, Entries: entries},
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpRuntimeCryptexEmbed,
			Family:  "runtime",
			Package: "producers/runtime/step",
			Reads:   []string{"payload", "cryptex"},
			Writes:  []string{"cryptex"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			er, ok := req.Settings.(producer.RuntimeCryptexEmbedRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("runtime.cryptex_embed: expected RuntimeCryptexEmbedRequest, got %T", req.Settings)
			}
			n, already, err := EmbedCryptex(er.PayloadDir, er.CryptexName, er.MountDir)
			return producer.Result{
				Output: producer.RuntimeCryptexEmbedResult{Embedded: n, Already: already},
			}, err
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpRuntimeStamp,
			Family:  "runtime",
			Package: "producers/runtime/step",
			Reads:   []string{"kc", "exe"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			sr, ok := req.Settings.(producer.RuntimeStampRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("runtime.stamp: expected RuntimeStampRequest, got %T", req.Settings)
			}
			stamped, line, err := StampBytes(sr.KC, sr.Exe, sr.Kext)
			return producer.Result{
				Output: producer.RuntimeStampResult{Stamped: stamped, Line: line},
			}, err
		}),
	}
}
