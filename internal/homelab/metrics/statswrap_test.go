package metrics_test

import (
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/AdGuardHome/internal/stats"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStats is a [stats.Interface] for tests.  It records the calls of the
// methods that the tests use.  A call of any other method panics, because the
// embedded interface is nil.
type fakeStats struct {
	stats.Interface

	updates []*stats.Entry
	starts  int
	closes  int
}

// Start implements the [stats.Interface] interface for *fakeStats.
func (s *fakeStats) Start() {
	s.starts++
}

// Close implements the [stats.Interface] interface for *fakeStats.
func (s *fakeStats) Close() (err error) {
	s.closes++

	return nil
}

// Update implements the [stats.Interface] interface for *fakeStats.
func (s *fakeStats) Update(e *stats.Entry) {
	s.updates = append(s.updates, e)
}

// ShouldCount implements the [stats.Interface] interface for *fakeStats.
func (s *fakeStats) ShouldCount(host string, _, _ uint16, _ []string) (ok bool) {
	return host != "ignored.example"
}

func TestWrap(t *testing.T) {
	t.Parallel()

	inner := &fakeStats{}
	c := newTestCollector()

	wrapped := metrics.Wrap(inner, c)
	require.NotNil(t, wrapped)

	e := newEntry(stats.RFiltered, time.Millisecond)
	wrapped.Update(e)
	wrapped.Update(e)

	// The wrapped statistics get the same entries.
	require.Len(t, inner.updates, 2)
	assert.Same(t, e, inner.updates[0])

	// The collector counts them.
	assert.Contains(t, page(t, c), `dnshome_dns_queries_total{result="blocked"} 2`+"\n")

	// The other methods go to the wrapped statistics.
	wrapped.Start()
	assert.Equal(t, 1, inner.starts)

	assert.True(t, wrapped.ShouldCount("counted.example", 0, 0, nil))
	assert.False(t, wrapped.ShouldCount("ignored.example", 0, 0, nil))

	require.NoError(t, wrapped.Close())
	assert.Equal(t, 1, inner.closes)
}

func TestWrap_nil(t *testing.T) {
	t.Parallel()

	// The callers compare the statistics with nil, so nil must stay nil.
	assert.Nil(t, metrics.Wrap(nil, newTestCollector()))
	assert.Nil(t, metrics.WrapStats(nil))
}

func TestWrapStats(t *testing.T) {
	t.Parallel()

	inner := &fakeStats{}

	wrapped := metrics.WrapStats(inner)
	require.NotNil(t, wrapped)

	wrapped.Update(newEntry(stats.RNotFiltered, time.Millisecond))

	require.Len(t, inner.updates, 1)
	assert.Contains(t, page(t, metrics.Default()), `dnshome_dns_queries_total{result="allowed"} `)
	assert.NotContains(
		t,
		page(t, metrics.Default()),
		`dnshome_dns_queries_total{result="allowed"} 0`+"\n",
	)
}
