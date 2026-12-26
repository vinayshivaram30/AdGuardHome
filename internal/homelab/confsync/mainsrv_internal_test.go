package confsync

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bundleResponse is the response of a request for the bundle.
type bundleResponse struct {
	header http.Header
	body   string
	status int
}

// requestBundle sends a request to the main server at addr.  header are pairs
// of a name and a value.
func requestBundle(
	tb testing.TB,
	method string,
	addr string,
	path string,
	header ...string,
) (resp *bundleResponse) {
	tb.Helper()

	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	req, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, nil)
	require.NoError(tb, err)

	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}

	httpResp, err := http.DefaultClient.Do(req)
	require.NoError(tb, err)
	testutil.CleanupAndRequireSuccess(tb, httpResp.Body.Close)

	body, err := io.ReadAll(httpResp.Body)
	require.NoError(tb, err)

	return &bundleResponse{
		header: httpResp.Header,
		body:   string(body),
		status: httpResp.StatusCode,
	}
}

func TestMainServer_ServeHTTP(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(100)
	api.set("user_rules", `["||secret-rule.example^"]`)

	srv, st := startTestMain(t, api, testVersion)
	addr := srv.Addr().String()
	auth := []string{"Authorization", "Bearer " + testToken}

	// Without the token the server sends nothing of the settings.
	for _, header := range [][]string{
		nil,
		{"Authorization", "Bearer " + strings.Repeat("x", len(testToken))},
		{"Authorization", "Bearer " + testToken + "x"},
		{"Authorization", "Bearer " + testToken[:len(testToken)-1]},
		{"Authorization", "Basic " + testToken},
		{"Authorization", testToken},
		{"Authorization", "bearer " + testToken},
	} {
		resp := requestBundle(t, http.MethodGet, addr, BundlePath, header...)
		assert.Equal(t, http.StatusUnauthorized, resp.status, "header %q", header)
		assert.Equal(t, "Bearer", resp.header.Get("WWW-Authenticate"))
		assert.NotContains(t, resp.body, "secret-rule")
		assert.Empty(t, resp.header.Get("ETag"))
	}

	assert.Equal(t, uint64(7), requestCount(st, requestRefused))

	// With the token.
	resp := requestBundle(t, http.MethodGet, addr, BundlePath, auth...)
	require.Equal(t, http.StatusOK, resp.status)
	assert.Equal(t, "application/json", resp.header.Get("Content-Type"))

	b := &Bundle{}
	require.NoError(t, json.Unmarshal([]byte(resp.body), b))
	assert.Equal(t, SchemaVersion, b.Schema)
	assert.Equal(t, testVersion, b.Version)
	assert.Len(t, b.Sections, len(allSections()))
	assert.JSONEq(t, `["||secret-rule.example^"]`, string(b.Sections["user_rules"]))
	require.NoError(t, b.validate(testVersion, allSections()))

	etag := resp.header.Get("ETag")
	require.Len(t, etag, 64+2)

	// The same bundle is not sent again.
	resp = requestBundle(t, http.MethodGet, addr, BundlePath, append(auth, "If-None-Match", etag)...)
	assert.Equal(t, http.StatusNotModified, resp.status)
	assert.Empty(t, resp.body)
	assert.Equal(t, etag, resp.header.Get("ETag"))

	// A change that has no meaning for the settings keeps the entity tag.
	api.set("user_rules", ` [ "||secret-rule.example^" ] `)
	resp = requestBundle(t, http.MethodGet, addr, BundlePath, append(auth, "If-None-Match", etag)...)
	assert.Equal(t, http.StatusNotModified, resp.status)

	// A change of the settings gives a new entity tag and the new bundle.
	api.set("user_rules", `["||other.example^"]`)
	resp = requestBundle(t, http.MethodGet, addr, BundlePath, append(auth, "If-None-Match", etag)...)
	assert.Equal(t, http.StatusOK, resp.status)
	assert.NotEqual(t, etag, resp.header.Get("ETag"))
	assert.Contains(t, resp.body, "other.example")

	// The listener can only send the bundle.
	resp = requestBundle(t, http.MethodPost, addr, BundlePath, auth...)
	assert.Equal(t, http.StatusMethodNotAllowed, resp.status)

	for _, path := range []string{"/", "/control/status", BundlePath + "/", "/sync/v1"} {
		resp = requestBundle(t, http.MethodGet, addr, path, auth...)
		assert.Equal(t, http.StatusNotFound, resp.status, "path %q", path)
	}

	assert.Equal(t, uint64(2), requestCount(st, requestSent))
	assert.Equal(t, uint64(2), requestCount(st, requestNotChanged))
	assert.Equal(t, uint64(8), requestCount(st, requestRefused))
}

func TestMainServer_ServeHTTP_notReady(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(100)
	api.notReady = true

	srv, st := startTestMain(t, api, testVersion)

	resp := requestBundle(
		t,
		http.MethodGet,
		srv.Addr().String(),
		BundlePath,
		"Authorization",
		"Bearer "+testToken,
	)
	assert.Equal(t, http.StatusServiceUnavailable, resp.status)
	assert.Equal(t, uint64(1), requestCount(st, requestFailed))
}

func TestMainServer_Shutdown(t *testing.T) {
	// No t.Parallel: no other server of these tests may run now, because it
	// could get the port that this test has just closed.

	conf := &Config{Role: RoleMain, Token: testToken, Addr: "127.0.0.1:0", Version: testVersion}
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	srv, err := StartMain(ctx, testLogger, conf, localapi.New(newFakeAPI(100)), newStatus(RoleMain))
	require.NoError(t, err)

	addr := srv.Addr().String()
	require.NoError(t, srv.Shutdown(ctx))
	require.NoError(t, srv.Shutdown(ctx), "a second shutdown is not an error")

	d := &net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		require.NoError(t, conn.Close())
	}

	assert.Error(t, err, "the port must be closed after the shutdown")

	_, err = StartMain(ctx, testLogger, &Config{Addr: "not an address"}, nil, nil)
	assert.ErrorContains(t, err, "listening on")
}

func TestBundle_validate(t *testing.T) {
	t.Parallel()

	ctx := testutil.ContextWithTimeout(t, testTimeout)
	sections := allSections()

	newBundle := func() (b *Bundle) {
		b, err := buildBundle(ctx, localapi.New(newFakeAPI(100)), sections, testVersion)
		require.NoError(t, err)

		return b
	}

	require.NoError(t, newBundle().validate(testVersion, sections))

	b := newBundle()
	b.Schema = SchemaVersion + 1
	err := b.validate(testVersion, sections)
	assert.ErrorContains(t, err, fmt.Sprintf("schema %d", SchemaVersion+1))
	assert.ErrorAs(t, err, new(*versionError))

	b = newBundle()
	delete(b.Sections, "access")
	err = b.validate(testVersion, sections)
	assert.ErrorContains(t, err, `bundle has no section "access"`)

	b = newBundle()
	b.Sections["parental"] = json.RawMessage(`{"enabled":`)
	err = b.validate(testVersion, sections)
	assert.ErrorContains(t, err, `section "parental"`)

	// A section that this server does not know is not an error.
	b = newBundle()
	b.Sections["from_a_newer_build"] = json.RawMessage(`{}`)
	assert.NoError(t, b.validate(testVersion, sections))
}

func TestStatus_writeMetrics(t *testing.T) {
	t.Parallel()

	mainStatus := newStatus(RoleMain)
	mainStatus.addRequest(requestSent)
	mainStatus.addRequest(requestSent)
	mainStatus.addRequest(requestRefused)

	b := &strings.Builder{}
	mainStatus.writeMetrics(b)

	assert.Equal(t, `# HELP dnshome_sync_role Role of this server in the synchronization. The value is always 1.
# TYPE dnshome_sync_role gauge
dnshome_sync_role{role="main"} 1
# HELP dnshome_sync_bundle_requests_total Requests of followers for the bundle, by result.
# TYPE dnshome_sync_bundle_requests_total counter
dnshome_sync_bundle_requests_total{result="sent"} 2
dnshome_sync_bundle_requests_total{result="not_changed"} 0
dnshome_sync_bundle_requests_total{result="refused"} 1
dnshome_sync_bundle_requests_total{result="failed"} 0
`, b.String())

	followerStatus := newStatus(RoleFollower)

	b.Reset()
	followerStatus.writeMetrics(b)
	assert.Contains(t, b.String(), "dnshome_sync_in_sync 0\n")
	assert.Contains(t, b.String(), "dnshome_sync_last_success_timestamp_seconds 0\n")

	followerStatus.addRound(roundApplied, testStart)
	followerStatus.addRound(roundUnchanged, testStart)
	followerStatus.addRound(roundFailed, testStart.Add(testTimeout))
	followerStatus.addSectionError("access")

	b.Reset()
	followerStatus.writeMetrics(b)

	assert.Equal(t, `# HELP dnshome_sync_role Role of this server in the synchronization. The value is always 1.
# TYPE dnshome_sync_role gauge
dnshome_sync_role{role="follower"} 1
# HELP dnshome_sync_in_sync 1 if the settings were the same as on the main server at the end of the last round.
# TYPE dnshome_sync_in_sync gauge
dnshome_sync_in_sync 0
# HELP dnshome_sync_last_success_timestamp_seconds Unix time of the last round that ended with the same settings as on the main server. 0 if none.
# TYPE dnshome_sync_last_success_timestamp_seconds gauge
dnshome_sync_last_success_timestamp_seconds 1700000000
# HELP dnshome_sync_rounds_total Rounds of the synchronization, by result.
# TYPE dnshome_sync_rounds_total counter
dnshome_sync_rounds_total{result="unchanged"} 1
dnshome_sync_rounds_total{result="applied"} 1
dnshome_sync_rounds_total{result="failed"} 1
dnshome_sync_rounds_total{result="version_differs"} 0
dnshome_sync_rounds_total{result="not_ready"} 0
# HELP dnshome_sync_section_errors_total Errors while a section of the settings was read or applied.
# TYPE dnshome_sync_section_errors_total counter
dnshome_sync_section_errors_total{section="user_rules"} 0
dnshome_sync_section_errors_total{section="filter_lists"} 0
dnshome_sync_section_errors_total{section="blocked_services"} 0
dnshome_sync_section_errors_total{section="safe_search"} 0
dnshome_sync_section_errors_total{section="safe_browsing"} 0
dnshome_sync_section_errors_total{section="parental"} 0
dnshome_sync_section_errors_total{section="rewrites"} 0
dnshome_sync_section_errors_total{section="access"} 1
dnshome_sync_section_errors_total{section="clients"} 0
dnshome_sync_section_errors_total{section="dns_settings"} 0
dnshome_sync_section_errors_total{section="protection"} 0
dnshome_sync_section_errors_total{section="query_log"} 0
dnshome_sync_section_errors_total{section="statistics"} 0
`, b.String())

	// The page of the collector shows the metrics.
	c := metrics.New("v0", "release", testStart)
	c.AddWriter(followerStatus.writeMetrics)

	page := &strings.Builder{}
	_, err := c.WriteTo(page)
	require.NoError(t, err)
	assert.Contains(t, page.String(), `dnshome_sync_role{role="follower"} 1`)
}
