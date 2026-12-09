//go:build !darwin

package work

import "time"

type procSampler struct{}
type spanTracker struct{ start time.Time }

func newProcSampler() *procSampler                     { return &procSampler{} }
func (*procSampler) close()                            {}
func (*procSampler) openSpan(t time.Time) *spanTracker { return &spanTracker{start: t} }
func (sp *spanTracker) finish(end time.Time, reportBytes int64) *Metrics {
	if sp == nil {
		return nil
	}
	return &Metrics{WallSec: end.Sub(sp.start).Seconds(), ReportBytes: reportBytes}
}
