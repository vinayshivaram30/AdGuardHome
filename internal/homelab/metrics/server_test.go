package metrics_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/AdGuardHome/internal/stats"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testTimeout is the common timeout for tests.
const testTimeout = 5 * time.Second

// testLogger is the common logger for tests.
var testLogger = slogutil.NewDiscardLogger()

// httpGet returns the status and the body of a GET request to url.
func httpGet(tb testing.TB, url string) (status int, body string) {
	tb.Helper()

	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(tb, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(tb, err)
	testutil.CleanupAndRequireSuccess(tb, resp.Body.Close)

	b, err := io.ReadAll(resp.Body)
	require.NoError(tb, err)

	return resp.StatusCode, string(b)
}

// startTestServer starts a server on a free local port and stops it when the
// test ends.
func startTestServer(tb testing.TB, c *metrics.Collector) (s *metrics.Server) {
	tb.Helper()

	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	s, err := metrics.Start(ctx, testLogger, "127.0.0.1:0", c)
	require.NoError(tb, err)
	require.NotNil(tb, s)

	tb.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()

		require.NoError(tb, s.Shutdown(shutdownCtx))
	})

	return s
}

func TestStart(t *testing.T) {
	t.Parallel()

	c := newTestCollector()
	c.Observe(newEntry(stats.RFiltered, time.Millisecond))

	s := startTestServer(t, c)
	base := "http://" + s.Addr().String()

	status, body := httpGet(t, base+metrics.Path)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `dnshome_dns_queries_total{result="blocked"} 1`+"\n")

	// The listener serves the page with the metrics and nothing else.
	for _, path := range []string{"/", "/control/status", "/metrics/", "/debug/pprof/"} {
		status, _ = httpGet(t, base+path)
		assert.Equal(t, http.StatusNotFound, status, path)
	}
}

func TestStart_addrInUse(t *testing.T) {
	t.Parallel()

	first := startTestServer(t, newTestCollector())

	ctx := testutil.ContextWithTimeout(t, testTimeout)
	second, err := metrics.Start(ctx, testLogger, first.Addr().String(), newTestCollector())
	require.Error(t, err)
	assert.Nil(t, second)
	assert.ErrorContains(t, err, "listening on")
}

func TestStart_shutdown(t *testing.T) {
	// No t.Parallel: no other server of these tests may run now, because it
	// could get the port that this test has just closed.

	ctx := testutil.ContextWithTimeout(t, testTimeout)
	s, err := metrics.Start(ctx, testLogger, "127.0.0.1:0", newTestCollector())
	require.NoError(t, err)

	// Shut down at once, possibly before the goroutine has started to serve.
	addr := s.Addr().String()
	require.NoError(t, s.Shutdown(ctx))

	// A second shutdown is not an error.
	require.NoError(t, s.Shutdown(ctx))

	d := &net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		require.NoError(t, conn.Close())
	}

	assert.Error(t, err, "the port must be closed after the shutdown")
}

func TestStartFromEnv(t *testing.T) {
	// No t.Parallel, because the test sets an environment variable.

	ctx := testutil.ContextWithTimeout(t, testTimeout)

	t.Run("off_by_default", func(t *testing.T) {
		t.Setenv(metrics.EnvAddr, "")

		assert.Nil(t, metrics.StartFromEnv(ctx, testLogger))
	})

	t.Run("bad_address", func(t *testing.T) {
		t.Setenv(metrics.EnvAddr, "not an address")

		// The DNS server must continue without the metrics.
		require.NotPanics(t, func() {
			assert.Nil(t, metrics.StartFromEnv(ctx, testLogger))
		})
	})

	t.Run("on", func(t *testing.T) {
		t.Setenv(metrics.EnvAddr, "127.0.0.1:0")

		s := metrics.StartFromEnv(ctx, testLogger)
		require.NotNil(t, s)
		testutil.CleanupAndRequireSuccess(t, func() (err error) {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()

			return s.Shutdown(shutdownCtx)
		})

		status, body := httpGet(t, "http://"+s.Addr().String()+metrics.Path)
		assert.Equal(t, http.StatusOK, status)
		assert.Contains(t, body, "dnshome_build_info{")
	})
}
