package metrics_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/AdGuardHome/internal/stats"
	"github.com/AdguardTeam/dnsproxy/proxy"
	"github.com/AdguardTeam/golibs/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Common values for tests.
const (
	testVersion = "v1.2.3-home.4"
	testChannel = "release"
)

// testStart is the start time of the collectors in tests.
var testStart = time.Unix(1_700_000_000, 0)

// newTestCollector returns a collector with the common test values.
func newTestCollector() (c *metrics.Collector) {
	return metrics.New(testVersion, testChannel, testStart)
}

// page returns the page with the metrics of c.
func page(tb testing.TB, c *metrics.Collector) (text string) {
	tb.Helper()

	b := &strings.Builder{}
	n, err := c.WriteTo(b)
	require.NoError(tb, err)
	require.Equal(tb, int64(b.Len()), n)

	return b.String()
}

// newEntry returns a valid statistics entry.
func newEntry(
	res stats.Result,
	d time.Duration,
	upstreams ...*proxy.UpstreamStatistics,
) (e *stats.Entry) {
	return &stats.Entry{
		Client:         "192.0.2.1",
		Domain:         "private-domain.example",
		UpstreamStats:  upstreams,
		Result:         res,
		ProcessingTime: d,
	}
}

func TestCollector_WriteTo(t *testing.T) {
	t.Parallel()

	c := newTestCollector()

	c.Observe(newEntry(stats.RNotFiltered, 2*time.Millisecond, &proxy.UpstreamStatistics{
		Address:       "https://dns.example.org:443/dns-query",
		QueryDuration: 15 * time.Millisecond,
	}))
	c.Observe(newEntry(stats.RFiltered, 300*time.Microsecond))
	c.Observe(newEntry(stats.RNotFiltered, 40*time.Millisecond, &proxy.UpstreamStatistics{
		Address:  "https://dns.example.org:443/dns-query",
		IsCached: true,
	}))
	c.Observe(newEntry(stats.RNotFiltered, 12*time.Second, &proxy.UpstreamStatistics{
		Address: "tls://dns.example.net:853",
		Error:   errors.Error("test error"),
	}))

	want := `# HELP dnshome_build_info Build information of the server. The value is always 1.
# TYPE dnshome_build_info gauge
dnshome_build_info{version="v1.2.3-home.4",channel="release",goversion="` + runtime.Version() + `"} 1
# HELP dnshome_start_time_seconds Unix time at which the counters of this page started.
# TYPE dnshome_start_time_seconds gauge
dnshome_start_time_seconds 1.7e+09
# HELP dnshome_dns_queries_total DNS requests processed, by result.
# TYPE dnshome_dns_queries_total counter
dnshome_dns_queries_total{result="allowed"} 3
dnshome_dns_queries_total{result="blocked"} 1
dnshome_dns_queries_total{result="blocked_safebrowsing"} 0
dnshome_dns_queries_total{result="rewritten_safesearch"} 0
dnshome_dns_queries_total{result="blocked_parental"} 0
# HELP dnshome_dns_cache_hits_total DNS answers that came from the cache of the server.
# TYPE dnshome_dns_cache_hits_total counter
dnshome_dns_cache_hits_total 1
# HELP dnshome_dns_processing_seconds Time to process a DNS request, in seconds.
# TYPE dnshome_dns_processing_seconds histogram
dnshome_dns_processing_seconds_bucket{le="0.001"} 1
dnshome_dns_processing_seconds_bucket{le="0.005"} 2
dnshome_dns_processing_seconds_bucket{le="0.01"} 2
dnshome_dns_processing_seconds_bucket{le="0.025"} 2
dnshome_dns_processing_seconds_bucket{le="0.05"} 3
dnshome_dns_processing_seconds_bucket{le="0.1"} 3
dnshome_dns_processing_seconds_bucket{le="0.25"} 3
dnshome_dns_processing_seconds_bucket{le="0.5"} 3
dnshome_dns_processing_seconds_bucket{le="1"} 3
dnshome_dns_processing_seconds_bucket{le="2.5"} 3
dnshome_dns_processing_seconds_bucket{le="5"} 3
dnshome_dns_processing_seconds_bucket{le="10"} 3
dnshome_dns_processing_seconds_bucket{le="+Inf"} 4
dnshome_dns_processing_seconds_sum 12.0423
dnshome_dns_processing_seconds_count 4
# HELP dnshome_upstream_queries_total DNS lookups sent to an upstream server. Cache hits are not included.
# TYPE dnshome_upstream_queries_total counter
dnshome_upstream_queries_total{upstream="https://dns.example.org:443"} 1
dnshome_upstream_queries_total{upstream="tls://dns.example.net:853"} 1
# HELP dnshome_upstream_errors_total DNS lookups sent to an upstream server that failed.
# TYPE dnshome_upstream_errors_total counter
dnshome_upstream_errors_total{upstream="https://dns.example.org:443"} 0
dnshome_upstream_errors_total{upstream="tls://dns.example.net:853"} 1
# HELP dnshome_upstream_query_seconds Time of a successful lookup at an upstream server, in seconds.
# TYPE dnshome_upstream_query_seconds summary
dnshome_upstream_query_seconds_sum{upstream="https://dns.example.org:443"} 0.015
dnshome_upstream_query_seconds_count{upstream="https://dns.example.org:443"} 1
dnshome_upstream_query_seconds_sum{upstream="tls://dns.example.net:853"} 0
dnshome_upstream_query_seconds_count{upstream="tls://dns.example.net:853"} 0
`

	assert.Equal(t, want, page(t, c))
}

func TestCollector_WriteTo_noRequests(t *testing.T) {
	t.Parallel()

	got := page(t, newTestCollector())

	assert.Contains(t, got, `dnshome_dns_queries_total{result="allowed"} 0`+"\n")
	assert.Contains(t, got, `dnshome_dns_processing_seconds_bucket{le="+Inf"} 0`+"\n")
	assert.Contains(t, got, "dnshome_dns_processing_seconds_sum 0\n")
	assert.Contains(t, got, "dnshome_dns_processing_seconds_count 0\n")
	assert.Contains(t, got, "# TYPE dnshome_upstream_queries_total counter\n")
	assert.NotContains(t, got, "upstream=")
	assert.NotContains(t, got, `result="unknown"`)
}

func TestCollector_Observe_privacy(t *testing.T) {
	t.Parallel()

	c := newTestCollector()
	c.Observe(newEntry(stats.RNotFiltered, time.Millisecond,
		&proxy.UpstreamStatistics{Address: "https://dns.example.org/account-id-123456"},
		&proxy.UpstreamStatistics{Address: "https://user:secret@doh.example.com:8443/dns-query"},
		&proxy.UpstreamStatistics{Address: "sdns://AQcAAAAAAAAADTkuOS45Ljk6ODQ0Mw"},
		&proxy.UpstreamStatistics{Address: "192.0.2.53:53"},
		&proxy.UpstreamStatistics{Address: ""},
	))

	got := page(t, c)

	for _, secret := range []string{
		"192.0.2.1",
		"private-domain.example",
		"account-id-123456",
		"user",
		"secret",
		"AQcAAAAA",
		"dns-query",
	} {
		assert.NotContains(t, got, secret)
	}

	for _, label := range []string{
		"https://dns.example.org",
		"https://doh.example.com:8443",
		"sdns",
		"192.0.2.53:53",
		"unknown",
	} {
		assert.Contains(t, got, fmt.Sprintf("dnshome_upstream_queries_total{upstream=%q} 1\n", label))
	}
}

func TestCollector_Observe_labelEscaping(t *testing.T) {
	t.Parallel()

	c := newTestCollector()
	c.Observe(newEntry(stats.RNotFiltered, time.Millisecond, &proxy.UpstreamStatistics{
		Address: "a\"b\\c\nd",
	}))

	assert.Contains(t, page(t, c), `dnshome_upstream_queries_total{upstream="a\"b\\c\nd"} 1`+"\n")
}

func TestCollector_Observe_badInput(t *testing.T) {
	t.Parallel()

	c := newTestCollector()

	require.NotPanics(t, func() {
		c.Observe(nil)
		c.Observe(newEntry(stats.RNotFiltered, time.Millisecond, nil))
		c.Observe(newEntry(0, -time.Second))
		c.Observe(newEntry(99, time.Millisecond, &proxy.UpstreamStatistics{
			Address:       "192.0.2.53:53",
			QueryDuration: -time.Second,
		}))
	})

	got := page(t, c)

	assert.Contains(t, got, `dnshome_dns_queries_total{result="unknown"} 2`+"\n")
	assert.Contains(t, got, `dnshome_dns_queries_total{result="allowed"} 1`+"\n")

	// A negative duration counts as zero.
	assert.Contains(t, got, `dnshome_dns_processing_seconds_bucket{le="0.001"} 3`+"\n")
	assert.Contains(t, got, "dnshome_dns_processing_seconds_sum 0.002\n")
	assert.Contains(t, got, `dnshome_upstream_query_seconds_sum{upstream="192.0.2.53:53"} 0`+"\n")
}

func TestCollector_Observe_bucketBounds(t *testing.T) {
	t.Parallel()

	c := newTestCollector()
	c.Observe(newEntry(stats.RNotFiltered, time.Millisecond))
	c.Observe(newEntry(stats.RNotFiltered, time.Millisecond+time.Nanosecond))
	c.Observe(newEntry(stats.RNotFiltered, 10*time.Second))
	c.Observe(newEntry(stats.RNotFiltered, 10*time.Second+time.Nanosecond))

	got := page(t, c)

	// An upper bound is inclusive.
	assert.Contains(t, got, `dnshome_dns_processing_seconds_bucket{le="0.001"} 1`+"\n")
	assert.Contains(t, got, `dnshome_dns_processing_seconds_bucket{le="0.005"} 2`+"\n")
	assert.Contains(t, got, `dnshome_dns_processing_seconds_bucket{le="10"} 3`+"\n")
	assert.Contains(t, got, `dnshome_dns_processing_seconds_bucket{le="+Inf"} 4`+"\n")
}

func TestCollector_Observe_upstreamLimit(t *testing.T) {
	t.Parallel()

	const (
		// limit is the number of upstreams that get a label of their own.  It
		// must be the same as the limit in the package.
		limit = 32
		extra = 8
		total = limit + extra
	)

	c := newTestCollector()
	for i := range total {
		// Two rounds, so that the upstreams above the limit are counted twice.
		for range 2 {
			c.Observe(newEntry(stats.RNotFiltered, time.Millisecond, &proxy.UpstreamStatistics{
				Address: fmt.Sprintf("192.0.2.%d:53", i),
			}))
		}
	}

	got := page(t, c)

	assert.Equal(t, limit+1, strings.Count(got, "dnshome_upstream_queries_total{"))
	assert.Contains(t, got, fmt.Sprintf(
		`dnshome_upstream_queries_total{upstream="other"} %d`+"\n",
		extra*2,
	))
	assert.Contains(t, got, `dnshome_upstream_queries_total{upstream="192.0.2.0:53"} 2`+"\n")
	assert.NotContains(t, got, fmt.Sprintf(`upstream="192.0.2.%d:53"`, total-1))
}

func TestCollector_Observe_concurrent(t *testing.T) {
	t.Parallel()

	const (
		goroutines = 16
		perRoutine = 500
	)

	c := newTestCollector()

	wg := &sync.WaitGroup{}
	for i := range goroutines {
		wg.Go(func() {
			for range perRoutine {
				c.Observe(newEntry(stats.RFiltered, time.Millisecond, &proxy.UpstreamStatistics{
					Address:       fmt.Sprintf("192.0.2.%d:53", i%4),
					QueryDuration: time.Millisecond,
				}))

				// Read while the others write.
				_, _ = c.WriteTo(io.Discard)
			}
		})
	}

	wg.Wait()

	got := page(t, c)
	total := goroutines * perRoutine

	assert.Contains(t, got, fmt.Sprintf(`dnshome_dns_queries_total{result="blocked"} %d`+"\n", total))
	assert.Contains(t, got, fmt.Sprintf("dnshome_dns_processing_seconds_count %d\n", total))
	assert.Contains(t, got, fmt.Sprintf(
		`dnshome_upstream_queries_total{upstream="192.0.2.0:53"} %d`+"\n",
		total/4,
	))
}

func TestCollector_ServeHTTP(t *testing.T) {
	t.Parallel()

	c := newTestCollector()
	c.Observe(newEntry(stats.RFiltered, time.Millisecond))

	testCases := []struct {
		name       string
		method     string
		wantAllow  string
		wantBody   string
		wantStatus int
	}{{
		name:       "get",
		method:     http.MethodGet,
		wantAllow:  "",
		wantBody:   `dnshome_dns_queries_total{result="blocked"} 1`,
		wantStatus: http.StatusOK,
	}, {
		name:       "head",
		method:     http.MethodHead,
		wantAllow:  "",
		wantBody:   "",
		wantStatus: http.StatusOK,
	}, {
		name:       "post",
		method:     http.MethodPost,
		wantAllow:  "GET, HEAD",
		wantBody:   "Method Not Allowed",
		wantStatus: http.StatusMethodNotAllowed,
	}, {
		name:       "delete",
		method:     http.MethodDelete,
		wantAllow:  "GET, HEAD",
		wantBody:   "Method Not Allowed",
		wantStatus: http.StatusMethodNotAllowed,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rw := httptest.NewRecorder()
			r := httptest.NewRequest(tc.method, metrics.Path, nil)

			c.ServeHTTP(rw, r)

			assert.Equal(t, tc.wantStatus, rw.Code)
			assert.Equal(t, tc.wantAllow, rw.Header().Get("Allow"))
			assert.Contains(t, rw.Body.String(), tc.wantBody)

			if tc.wantStatus == http.StatusOK {
				assert.Equal(
					t,
					"text/plain; version=0.0.4; charset=utf-8",
					rw.Header().Get("Content-Type"),
				)
			}
		})
	}
}

func TestCollector_AddWriter(t *testing.T) {
	t.Parallel()

	c := newTestCollector()
	before := page(t, c)

	c.AddWriter(func(b *strings.Builder) {
		name := metrics.Namespace + "_test_total"
		metrics.WriteHeader(b, name, "A test metric.", "counter")
		metrics.WriteSample(b, name, metrics.Labels("kind", `a"b`), "7")
	})
	c.AddWriter(func(b *strings.Builder) {
		metrics.WriteSample(b, "second", "", "1")
	})

	want := before + `# HELP dnshome_test_total A test metric.
# TYPE dnshome_test_total counter
dnshome_test_total{kind="a\"b"} 7
second 1
`

	assert.Equal(t, want, page(t, c))
}
