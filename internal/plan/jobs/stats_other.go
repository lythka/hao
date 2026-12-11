//go:build !darwin

package jobs

import (
	"github.com/lythka/hao/internal/core/work"
	"time"
)

type procSampler struct{}
type spanTracker struct{ start time.Time }

func newProcSampler() *procSampler                     { return &procSampler{} }
func (*procSampler) close()                            {}
func (*procSampler) openSpan(t time.Time) *spanTracker { return &spanTracker{start: t} }
func (sp *spanTracker) finish(end time.Time, reportBytes int64) *work.Metrics {
	if sp == nil {
		return nil
	}
	return &work.Metrics{WallSec: end.Sub(sp.start).Seconds(), ReportBytes: reportBytes}
}
