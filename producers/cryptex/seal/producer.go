package cryptex

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/diskio"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
	"github.com/lythka/hao/producers/cryptex/seal/cachefix"
)

// Wiring holds host-injected dependencies for cryptex/seal producers so the
// producer package never reaches into disk/ or other producer families.
type Wiring struct {
	NewDMG           func(run func(context.Context, string, ...string) ([]byte, error)) diskio.DMG
	EmbedLaunchers   func(ctx context.Context, payloadDir, cryptexName, mountDir string) (int, int, error)
	InstallDriverKit func(ctx context.Context, rep *work.Report, artifactDir string, targetRoot *os.Root) error
	PlanCarrier      func(cache, row *os.Root) (*producer.IdentityCarrierResult, error)
	RunRebuild       func(ctx context.Context, rep *work.Report, w worker.Worker, payload any, outDir string) (*worker.Result, error)
	ProducerStamps   func() map[string]string
}

// Producers returns the stamped B2 Producers owned by producers/cryptex/seal.
func Producers(w Wiring) []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:         producer.OpCryptexSeal,
			Family:       "cryptex",
			Package:      "producers/cryptex/seal",
			Reads:        []string{"system", "preboot", "data", "recipe", "cache", "driverkit"},
			Writes:       []string{"preboot", "data"},
			HookRecipes:  []string{"golden-gate-userspace", "golden-gate-shared-cache-install"},
			StageRecipes: []string{"golden-gate-userspace", "golden-gate-shared-cache", "golden-gate-shared-cache-catalog", "golden-gate-shared-cache-install"},
			BuildRecipes: []string{"golden-gate-userspace", "golden-gate-shared-cache-install"},
			ReadFromShare: map[string]string{
				"golden-gate-userspace": "golden_gate_userspace\nhao_runtime\n",
			},
			StageAssets: map[string][]producer.StageAsset{
				"golden-gate-userspace": {
					{Src: "cryptex/seal/cachefix/data/compat-locators.json", Dst: "compat-locators.json"},
					{Src: "cryptex/seal/cachefix/data/model-gates.json", Dst: "model-gates.json"},
					{Src: "cryptex/seal/cachefix/data/prespecialization-26B131.json", Dst: "prespecialization.json"},
				},
			},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("cryptex.seal: expected HookContext, got %T", req.Settings)
			}
			var dmgHandle diskio.DMG
			if w.NewDMG != nil {
				dmgHandle = w.NewDMG(hc.RunApple)
			}
			var stamps map[string]string
			if w.ProducerStamps != nil {
				stamps = w.ProducerStamps()
			}
			step := &Step{
				Tools:            Tools{DMG: dmgHandle, Apple: hc.RunApple, Say: req.Say},
				System:           hc.SystemPath,
				Preboot:          hc.PrebootPath,
				PrebootRoot:      hc.PrebootRoot,
				PrebootDevice:    hc.PrebootDevice,
				Data:             hc.DataPath,
				DataDevice:       hc.DataDevice,
				Group:            hc.Group,
				Recipe:           hc.UserspaceDir,
				Cache:            hc.CacheRecipeDir,
				Families:         hc.CacheFamilyDir,
				DriverKit:        hc.DriverKitDir,
				Target:           cachefix.Target{Model: hc.TargetModel, Data: hc.TargetData},
				SealedCacheDir:   hc.SealedCacheDir,
				KitInputsDigest:  hc.KitInputsDigest,
				ProducerStamps:   stamps,
				CheckPrivate:     hc.CheckPrivate,
				EmbedLaunchers:   w.EmbedLaunchers,
				InstallDriverKit: w.InstallDriverKit,
				PlanCarrier:      w.PlanCarrier,
				RunRebuild:       w.RunRebuild,
			}
			sysDelta := &delta.Delta{
				Part: delta.PartSystem,
				Entries: []delta.Entry{
					{Path: recordPath, Reason: "golden-gate-userspace cryptex record"},
				},
			}
			if hc.Phase == "prepare" || hc.Recipe == "golden-gate-userspace" {
				if err := step.Prepare(ctx); err != nil {
					return producer.Result{}, err
				}
				if step.Cache != "" {
					return producer.Result{Delta: sysDelta}, nil
				}
				if err := step.Apply(ctx, req.Report); err != nil {
					return producer.Result{}, err
				}
				return producer.Result{Delta: sysDelta}, nil
			}
			if err := step.Apply(ctx, req.Report); err != nil {
				return producer.Result{}, err
			}
			if step.Cache != "" {
				sysDelta.Entries = append(sysDelta.Entries, delta.Entry{Path: foldRecord, Reason: "shared cache fold record"})
			}
			return producer.Result{Delta: sysDelta}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpCryptexPreflight,
			Family:  "cryptex",
			Package: "producers/cryptex/seal",
			Pure:    true,
			Reads:   []string{"cache"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			cacheView := req.Views["cache"]
			if cacheView == nil || cacheView.Root() == nil {
				return producer.Result{}, errors.New("cryptex.preflight: read-only cache view is required")
			}
			filesDir := ""
			if ov := req.Views["overlays"]; ov != nil && ov.Root() != nil {
				filesDir = ov.Root().Name()
			}
			return producer.Result{}, PreflightKit(ctx, cacheView.Root().Name(), filesDir, nil)
		}),
	}
}
