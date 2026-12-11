package tahoe

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Producers returns the stamped B2 Producers for Tahoe donor extraction and installation.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpTahoeInstall,
			Family:  "inputs",
			Package: "producers/inputs/tahoe",
			Reads:   []string{"artifact"},
			Writes:  []string{"target"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			tr, ok := req.Settings.(producer.TahoeInstallRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.tahoe.install: expected TahoeInstallRequest, got %T", req.Settings)
			}
			return producer.Result{}, Install(ctx, req.Report, tr.ArtifactDir, tr.TargetRoot, tr.Role)
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpDonorTahoe,
			Family:  "inputs",
			Package: "producers/inputs/tahoe",
			Rows:    Rows,
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			rb, ok := req.Settings.(producer.RowBuildRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.tahoe: expected RowBuildRequest, got %T", req.Settings)
			}
			c := Config{Top: rb.Top, Store: rb.Store, Images: rb.ImagePath, Work: rb.WorkDir, Commit: rb.Commit}
			if rb.Extra != nil {
				c.Package, _ = rb.Extra["package"].(string)
				c.PackagePin, _ = rb.Extra["package_pin"].(apple27.Pin)
				c.Image, _ = rb.Extra["image"].(string)
				c.ImagePin, _ = rb.Extra["image_pin"].(apple27.Pin)
				c.Taken, _ = rb.Extra["taken"].(func() error)
				c.KDK, _ = rb.Extra["kdk"].(string)
				c.Tool, _ = rb.Extra["tool"].(string)
				c.ToolPin, _ = rb.Extra["tool_pin"].(apple27.Pin)
			}
			return producer.Result{}, Make(ctx, req.Report, c)
		}),
	}
}
