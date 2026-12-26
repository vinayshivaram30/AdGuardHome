package confsync

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFollower_sync(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	srv, mainStatus := startTestMain(t, mainAPI, testVersion)
	f, _ := newTestFollower(t, followerAPI, srv.Addr().String(), testToken, testVersion)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// The servers start with the same settings.
	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundUnchanged, res)
	assert.Zero(t, followerAPI.writeCount())

	// A change on the main server reaches the follower.
	mainAPI.set("user_rules", `["||ads.example^","@@||good.example^"]`)
	mainAPI.set("blocked_services", `{"schedule":{"time_zone":"Asia/Kolkata"},"ids":["youtube","tiktok"]}`)
	mainAPI.set("parental", `{"enabled":true}`)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
	assert.Equal(t, `["||ads.example^","@@||good.example^"]`, followerAPI.get("user_rules"))
	assert.Equal(t, 3, followerAPI.writeCount(), "only the changed sections are written")

	// Nothing changed: no write, and the main server sends no data.
	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundUnchanged, res)
	assert.Equal(t, 3, followerAPI.writeCount())
	assert.Equal(t, uint64(1), requestCount(mainStatus, requestNotChanged))
	assert.Equal(t, uint64(2), requestCount(mainStatus, requestSent))

	// A change by hand on the follower is put back.
	followerAPI.set("user_rules", `["||changed-on-follower.example^"]`)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)

	// A list that is removed on the main server is removed on the follower.
	mainAPI.set("user_rules", `[]`)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
}

func TestFollower_sync_emptyForms(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	srv, _ := startTestMain(t, mainAPI, testVersion)
	f, _ := newTestFollower(t, followerAPI, srv.Addr().String(), testToken, testVersion)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// The API gives null, an empty list, or no member at all for a list
	// without items.  These must not count as a difference.
	mainAPI.set("user_rules", `null`)
	mainAPI.set("access", `{"blocked_hosts":["version.bind"]}`)
	followerAPI.set("user_rules", `[]`)
	followerAPI.set(
		"access",
		`{"allowed_clients":null,"disallowed_clients":[],"blocked_hosts":["version.bind"]}`,
	)

	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundUnchanged, res)
	assert.Zero(t, followerAPI.writeCount())
}

func TestFollower_sync_mainOff(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	srv, _ := startTestMain(t, mainAPI, testVersion)
	f, st := newTestFollower(t, followerAPI, srv.Addr().String(), testToken, testVersion)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	mainAPI.set("user_rules", `["||ads.example^"]`)
	f.now = func() (now time.Time) { return time.Unix(1_700_000_000, 0) }
	f.round(ctx)
	requireSameState(t, mainAPI, followerAPI)
	require.True(t, st.inSync)

	require.NoError(t, srv.Shutdown(ctx))

	f.now = func() (now time.Time) { return time.Unix(1_700_000_900, 0) }
	f.round(ctx)

	// The follower keeps the last settings and shows that it is behind.
	assert.Equal(t, `["||ads.example^"]`, followerAPI.get("user_rules"))
	assert.False(t, st.inSync)
	assert.Equal(t, int64(1_700_000_000), st.lastSuccess.Unix())
	assert.Equal(t, uint64(1), st.rounds[roundApplied])
	assert.Equal(t, uint64(1), st.rounds[roundFailed])
}

func TestFollower_sync_refused(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		token       string
		mainVersion string
		wantRes     string
		wantErrMsg  string
	}{{
		name:        "wrong_token",
		token:       strings.Repeat("x", MinTokenLen),
		mainVersion: testVersion,
		wantRes:     roundFailed,
		wantErrMsg:  "status 401",
	}, {
		name:        "other_minor_version",
		token:       testToken,
		mainVersion: "v1.1.0-home.1",
		wantRes:     roundVersionDiffers,
		wantErrMsg:  `main server has version "v1.1.0-home.1"`,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
			srv, _ := startTestMain(t, mainAPI, tc.mainVersion)
			f, st := newTestFollower(t, followerAPI, srv.Addr().String(), tc.token, testVersion)
			ctx := testutil.ContextWithTimeout(t, testTimeout)

			mainAPI.set("user_rules", `["||ads.example^"]`)

			res, err := f.sync(ctx)
			require.Error(t, err)
			assert.Equal(t, tc.wantRes, res)
			assert.ErrorContains(t, err, tc.wantErrMsg)

			// Nothing is applied.
			assert.Zero(t, followerAPI.writeCount())
			assert.Equal(t, `[]`, followerAPI.get("user_rules"))

			f.round(ctx)
			assert.False(t, st.inSync)
		})
	}
}

func TestFollower_sync_otherPatchVersion(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	srv, _ := startTestMain(t, mainAPI, "v1.0.9-home.7")
	f, _ := newTestFollower(t, followerAPI, srv.Addr().String(), testToken, testVersion)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	mainAPI.set("user_rules", `["||ads.example^"]`)

	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
}

func TestFollower_sync_notReady(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	srv, mainStatus := startTestMain(t, mainAPI, testVersion)
	f, _ := newTestFollower(t, followerAPI, srv.Addr().String(), testToken, testVersion)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// A follower without its first-run setup waits and does not ask the main
	// server.
	followerAPI.notReady = true

	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundNotReady, res)
	assert.Zero(t, requestTotal(mainStatus))

	// A main server without its first-run setup has no bundle.
	followerAPI.notReady = false
	mainAPI.notReady = true

	res, err = f.sync(ctx)
	require.Error(t, err)
	assert.Equal(t, roundFailed, res)
	assert.ErrorContains(t, err, "status 503")
	assert.Zero(t, followerAPI.writeCount())
}

func TestFollower_sync_sectionErrors(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	srv, _ := startTestMain(t, mainAPI, testVersion)
	f, st := newTestFollower(t, followerAPI, srv.Addr().String(), testToken, testVersion)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	mainAPI.set("user_rules", `["||ads.example^"]`)
	mainAPI.set("safe_search", `{"enabled":true,"google":true,"youtube":false}`)
	mainAPI.set("parental", `{"enabled":true}`)

	// The follower refuses one section and silently ignores another one.
	followerAPI.refuse["safe_search"] = true
	followerAPI.ignore["parental"] = true

	res, err := f.sync(ctx)
	require.Error(t, err)
	assert.Equal(t, roundFailed, res)
	assert.ErrorContains(t, err, `section "safe_search": applying`)
	assert.ErrorContains(t, err, "refused by the test")
	assert.ErrorContains(t, err, `section "parental": the settings still differ after applying`)

	// The other sections are applied.
	assert.Equal(t, `["||ads.example^"]`, followerAPI.get("user_rules"))
	assert.Equal(t, uint64(1), st.sectionErrors["safe_search"])
	assert.Equal(t, uint64(1), st.sectionErrors["parental"])
	assert.Zero(t, st.sectionErrors["user_rules"])

	// The next round tries again and succeeds when the cause is gone.
	followerAPI.refuse["safe_search"] = false
	followerAPI.ignore["parental"] = false

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
}

func TestReadBundle(t *testing.T) {
	t.Parallel()

	b, err := readBundle(strings.NewReader(`{"schema":1,"version":"v1.0.3","sections":{"a":[1]}}`))
	require.NoError(t, err)
	assert.Equal(t, 1, b.Schema)
	assert.Equal(t, "v1.0.3", b.Version)
	assert.JSONEq(t, `[1]`, string(b.Sections["a"]))

	_, err = readBundle(strings.NewReader(`<html>not a bundle</html>`))
	assert.ErrorContains(t, err, "decoding bundle")

	_, err = readBundle(io.LimitReader(neverEnding('x'), maxBundleSize+10))
	assert.ErrorContains(t, err, "bundle is larger than")
}

// neverEnding is a reader that gives the same byte forever.
type neverEnding byte

// type check
var _ io.Reader = neverEnding(0)

// Read implements the [io.Reader] interface for neverEnding.
func (b neverEnding) Read(p []byte) (n int, err error) {
	for i := range p {
		p[i] = byte(b)
	}

	return len(p), nil
}

func TestFollower_sync_mainIsNotOurServer(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		handler    http.HandlerFunc
		name       string
		wantErrMsg string
	}{{
		name: "redirect_is_not_followed",
		handler: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://192.0.2.1/steal-the-token", http.StatusFound)
		},
		wantErrMsg: "status 302",
	}, {
		name: "not_json",
		handler: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html>a login page</html>")
		},
		wantErrMsg: "decoding bundle",
	}, {
		name: "not_modified_without_request",
		handler: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotModified)
		},
		wantErrMsg: "status 304 without a request for it",
	}, {
		name: "bundle_without_sections",
		handler: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"schema":%d,"version":%q,"sections":{}}`, SchemaVersion, testVersion)
		},
		wantErrMsg: "bad bundle: bundle has no section",
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)

			followerAPI := newFakeAPI(100)
			addr := strings.TrimPrefix(srv.URL, "http://")
			f, _ := newTestFollower(t, followerAPI, addr, testToken, testVersion)
			ctx := testutil.ContextWithTimeout(t, testTimeout)

			res, err := f.sync(ctx)
			require.Error(t, err)
			assert.Equal(t, roundFailed, res)
			assert.ErrorContains(t, err, tc.wantErrMsg)
			assert.Zero(t, followerAPI.writeCount())
		})
	}
}
