package metrics

import "github.com/AdguardTeam/AdGuardHome/internal/stats"

// statsWrapper is a [stats.Interface] that passes every call to the wrapped
// statistics and also counts each entry in a [Collector].
type statsWrapper struct {
	stats.Interface

	collector *Collector
}

// type check
var _ stats.Interface = (*statsWrapper)(nil)

// Update implements the [stats.Interface] interface for *statsWrapper.
func (w *statsWrapper) Update(e *stats.Entry) {
	w.collector.Observe(e)
	w.Interface.Update(e)
}

// Wrap returns statistics that pass every call to s and also count each entry
// in c.  It returns nil if s is nil.  c must not be nil.
func Wrap(s stats.Interface, c *Collector) (wrapped stats.Interface) {
	if s == nil {
		return nil
	}

	return &statsWrapper{
		Interface: s,
		collector: c,
	}
}

// WrapStats is [Wrap] with the collector of the process, see [Default].
func WrapStats(s stats.Interface) (wrapped stats.Interface) {
	return Wrap(s, Default())
}
