package localapi_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testTimeout is the common timeout for tests.
const testTimeout = 1 * time.Second

func TestAPI_Do(t *testing.T) {
	t.Parallel()

	var gotContentType, gotRemoteAddr, gotBody string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		gotRemoteAddr = r.RemoteAddr

		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)

		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte(`{"a":1}`))
		case "/empty":
			// Write nothing: the status is 200.
		case "/redirect":
			http.Redirect(w, r, "/install.html", http.StatusFound)
		default:
			http.Error(w, strings.Repeat("e", 300), http.StatusBadRequest)
		}
	})

	api := localapi.New(h)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	resp, err := api.Do(ctx, http.MethodGet, "/ok", nil)
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(resp))
	assert.Empty(t, gotContentType, "a request without a body has no content type")
	assert.Equal(t, "127.0.0.1:0", gotRemoteAddr)

	resp, err = api.Do(ctx, http.MethodPost, "/ok", map[string]int{"b": 2})
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(resp))
	assert.Equal(t, "application/json", gotContentType)
	assert.JSONEq(t, `{"b":2}`, gotBody)

	resp, err = api.Do(ctx, http.MethodGet, "/empty", nil)
	require.NoError(t, err)
	assert.Empty(t, resp)

	_, err = api.Do(ctx, http.MethodGet, "/redirect", nil)
	assert.ErrorContains(t, err, "GET /redirect: status 302")

	_, err = api.Do(ctx, http.MethodPut, "/bad", nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "PUT /bad: status 400: eee")
	assert.Less(t, len(err.Error()), 260, "a long response is cut in the error")

	var apiErr *localapi.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.Status())

	_, err = api.Do(ctx, http.MethodPost, "/ok", make(chan int))
	assert.ErrorContains(t, err, "encoding request")
}

func TestAPI_Ready(t *testing.T) {
	t.Parallel()

	ready := false
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready {
			// The server sends a redirect to the setup page before its
			// first-run setup.
			http.Redirect(w, r, "/install.html", http.StatusFound)

			return
		}

		assert.Equal(t, "/control/status", r.URL.Path)
		_, _ = w.Write([]byte(`{"running":true}`))
	})

	api := localapi.New(h)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	assert.False(t, api.Ready(ctx))

	ready = true
	assert.True(t, api.Ready(ctx))
}
