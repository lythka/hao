package tahoe

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/inputs/apple27"
)

type nopSink struct{}

func (nopSink) Put(work.Event)                                                {}
func (nopSink) Now() time.Time                                                { return time.Time{} }
func (nopSink) Context() context.Context                                      { return context.Background() }
func (nopSink) UndoAt(int, string, func(context.Context) error)               {}
func (nopSink) OpenSpan(time.Time) func(time.Time, int64) *work.Metrics       { return func(time.Time, int64) *work.Metrics { return nil } }

// Producers returns the stamped B2 Producers for Tahoe donor extraction and installation.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpTahoeInstall,
			Family:  "inputs",
			Package: "producers/inputs/tahoe",
			Pure:    true,
			Reads:   []string{"artifact"},
			Writes:  []string{"target"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			artView := req.Views["artifact"]
			if artView == nil || artView.Root() == nil {
				return producer.Result{}, errors.New("donor.tahoe.install: read-only artifact view is required")
			}
			ts, ok := req.Settings.(producer.TahoeInstallSettings)
			if !ok || ts.Role == "" {
				return producer.Result{}, fmt.Errorf("donor.tahoe.install: expected TahoeInstallSettings with Role, got %T", req.Settings)
			}
			plan, err := PlanInstall(artView.Root(), ts.Role)
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{Output: plan}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpDonorTahoe,
			Family:  "inputs",
			Package: "producers/inputs/tahoe",
			Pure:    true,
			Reads:   []string{"repo", "package", "images", "kdk", "tool"},
			Writes:  []string{"row"},
			Rows:    Rows,
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("donor.tahoe: private StageDir is required")
			}
			repoView := req.Views["repo"]
			pkgView := req.Views["package"]
			imgView := req.Views["images"]
			kdkView := req.Views["kdk"]
			toolView := req.Views["tool"]
			if repoView == nil || repoView.Root() == nil ||
				pkgView == nil || pkgView.Root() == nil ||
				imgView == nil || imgView.Root() == nil ||
				kdkView == nil || kdkView.Root() == nil ||
				toolView == nil || toolView.Root() == nil {
				return producer.Result{}, errors.New("donor.tahoe: read-only repo, package, images, kdk, and tool views are required")
			}
			s, ok := req.Settings.(producer.DonorTahoeSettings)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.tahoe: expected DonorTahoeSettings, got %T", req.Settings)
			}
			rep := req.Report
			if rep == nil {
				rep = work.NewReport("donor.tahoe", nopSink{})
			}
			c := Config{
				Top:        repoView.Root().Name(),
				Package:    filepath.Join(pkgView.Root().Name(), filepath.FromSlash(s.PackageFile)),
				PackagePin: apple27.Pin(s.PackagePin),
				Images:     imgView.Root().Name(),
				KDK:        filepath.Join(kdkView.Root().Name(), filepath.FromSlash(s.KDKFile)),
				Tool:       filepath.Join(toolView.Root().Name(), filepath.FromSlash(s.ToolFile)),
				ToolPin:    apple27.Pin(s.ToolPin),
				Commit:     s.Commit,
			}
			if err := StageTo(ctx, rep, c, req.StageDir); err != nil {
				return producer.Result{}, err
			}
			arts := make([]artifact.Artifact, 0, len(Rows))
			for _, name := range Rows {
				scope := artifact.ScopeSlice
				if name == "tahoe_kmutil" || name == "tahoe_basesystem" {
					scope = artifact.ScopeFile
				}
				arts = append(arts, artifact.Artifact{
					Name:  name,
					Kind:  artifact.ArtifactBlob,
					Scope: scope,
					Path:  name,
				})
			}
			return producer.Result{Artifacts: arts}, nil
		}),
	}
}
