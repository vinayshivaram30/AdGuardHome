package clientpause

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startTestServer starts a control server for m on a free local port and stops
// it when the test ends.  It returns the base URL of the server.
func startTestServer(tb testing.TB, m *Manager) (baseURL string) {
	tb.Helper()

	conf := &Config{Addr: "127.0.0.1:0", Token: testToken}
	ctx := testutil.ContextWithTimeout(tb, testTimeout)

	s, err := StartServer(ctx, testLogger, conf, m)
	require.NoError(tb, err)

	tb.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()

		require.NoError(tb, s.Shutdown(shutdownCtx))
	})

	return "http://" + s.Addr().String()
}

// call sends a control call and returns the status and the body.
func call(tb testing.TB, method, target, token, body string) (status int, respBody string) {
	tb.Helper()

	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	require.NoError(tb, err)

	if token != "" {
		req.Header.Set("Authorization", bearerPrefix+token)
	}

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	require.NoError(tb, err)

	data, err := io.ReadAll(resp.Body)
	require.NoError(tb, err)
	require.NoError(tb, resp.Body.Close())

	return resp.StatusCode, string(data)
}

func TestServer(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV, strings.Replace(testTablet, `"Tablet"`, `"Kids tablet"`, 1))
	m, clock, _ := newTestManager(t, api)
	base := startTestServer(t, m)
	pauseTV := base + "/control/v1/clients/TV/pause"

	// Each call needs the token.
	for _, token := range []string{"", "wrong", testToken + "x"} {
		status, body := call(t, http.MethodPost, pauseTV, token, `{"minutes": 10}`)
		assert.Equal(t, http.StatusUnauthorized, status)
		assert.JSONEq(t, `{"error": "a valid token is required"}`, body)
	}

	status, _ := call(t, http.MethodGet, base+PathPauses, "", "")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Zero(t, api.updateCount())

	// Start a pause.
	status, body := call(t, http.MethodPost, pauseTV, testToken, `{"minutes": 10}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `{"name": "TV", "until": "2023-11-14T22:23:20Z", "minutes_left": 10}`, body)
	assert.JSONEq(t, testTVPaused, api.client(t, "TV"))

	// A name with a space.
	kids := base + "/control/v1/clients/" + url.PathEscape("Kids tablet") + "/pause"
	status, body = call(t, http.MethodPost, kids, testToken, `{"minutes": 240}`)
	require.Equal(t, http.StatusOK, status, body)

	clock.add(time.Minute)

	status, body = call(t, http.MethodGet, base+PathPauses, testToken, "")
	require.Equal(t, http.StatusOK, status)

	list := struct {
		Pauses []Info `json:"pauses"`
	}{}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Pauses, 2)
	assert.Equal(t, Info{Until: testStart.Add(4 * time.Hour), Name: "Kids tablet", MinutesLeft: 239}, list.Pauses[0])
	assert.Equal(t, Info{Until: testStart.Add(10 * time.Minute), Name: "TV", MinutesLeft: 9}, list.Pauses[1])

	// End a pause.
	status, body = call(t, http.MethodDelete, pauseTV, testToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `{"name": "TV", "paused": false}`, body)
	assert.JSONEq(t, testTV, api.client(t, "TV"))

	status, body = call(t, http.MethodDelete, pauseTV, testToken, "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.JSONEq(t, `{"error": "this client is not paused"}`, body)
}

func TestServer_badRequests(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV)
	m, _, _ := newTestManager(t, api)
	base := startTestServer(t, m)
	pauseTV := base + "/control/v1/clients/TV/pause"

	testCases := []struct {
		name       string
		method     string
		target     string
		body       string
		wantBody   string
		wantStatus int
	}{{
		name:       "no_body",
		method:     http.MethodPost,
		target:     pauseTV,
		body:       ``,
		wantBody:   "the body must be JSON",
		wantStatus: http.StatusBadRequest,
	}, {
		name:       "zero_minutes",
		method:     http.MethodPost,
		target:     pauseTV,
		body:       `{"minutes": 0}`,
		wantBody:   "minutes must be from 1 to 240",
		wantStatus: http.StatusBadRequest,
	}, {
		name:       "too_long",
		method:     http.MethodPost,
		target:     pauseTV,
		body:       `{"minutes": 241}`,
		wantBody:   "minutes must be from 1 to 240",
		wantStatus: http.StatusBadRequest,
	}, {
		name:       "minutes_as_text",
		method:     http.MethodPost,
		target:     pauseTV,
		body:       `{"minutes": "ten"}`,
		wantBody:   "the body must be JSON",
		wantStatus: http.StatusBadRequest,
	}, {
		name:       "large_body",
		method:     http.MethodPost,
		target:     pauseTV,
		body:       `{"minutes": 10, "x": "` + strings.Repeat("x", 2*maxBodyLen) + `"}`,
		wantBody:   "the body must be JSON",
		wantStatus: http.StatusBadRequest,
	}, {
		name:       "no_such_client",
		method:     http.MethodPost,
		target:     base + "/control/v1/clients/Fridge/pause",
		body:       `{"minutes": 10}`,
		wantBody:   "no persistent client with this name",
		wantStatus: http.StatusNotFound,
	}, {
		name:       "wrong_method",
		method:     http.MethodGet,
		target:     pauseTV,
		body:       ``,
		wantBody:   "",
		wantStatus: http.StatusMethodNotAllowed,
	}, {
		name:       "other_path",
		method:     http.MethodGet,
		target:     base + "/control/status",
		body:       ``,
		wantBody:   "",
		wantStatus: http.StatusNotFound,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			status, body := call(t, tc.method, tc.target, testToken, tc.body)
			assert.Equal(t, tc.wantStatus, status)
			assert.Contains(t, body, tc.wantBody)
		})
	}

	t.Run("server_refuses", func(t *testing.T) {
		// Not parallel: it changes the fake API.
		api.change(func() { api.refuse = true })
		t.Cleanup(func() { api.change(func() { api.refuse = false }) })

		status, body := call(t, http.MethodPost, pauseTV, testToken, `{"minutes": 10}`)
		assert.Equal(t, http.StatusBadGateway, status)
		assert.NotContains(t, body, "refused by the test", "the cause stays in the log of the server")
	})
}

func TestStartServer_portInUse(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t)
	m, _, _ := newTestManager(t, api)
	base := startTestServer(t, m)

	conf := &Config{Addr: strings.TrimPrefix(base, "http://"), Token: testToken}
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	_, err := StartServer(ctx, testLogger, conf, m)
	assert.ErrorContains(t, err, "listening on")
}

func TestServer_Shutdown_atOnce(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t)
	m, _, _ := newTestManager(t, api)
	conf := &Config{Addr: "127.0.0.1:0", Token: testToken}
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	s, err := StartServer(ctx, testLogger, conf, m)
	require.NoError(t, err)

	addr := s.Addr().String()
	require.NoError(t, s.Shutdown(ctx))

	// The port is free again.
	conf.Addr = addr
	s, err = StartServer(ctx, testLogger, conf, m)
	require.NoError(t, err)
	require.NoError(t, s.Shutdown(ctx))
}
