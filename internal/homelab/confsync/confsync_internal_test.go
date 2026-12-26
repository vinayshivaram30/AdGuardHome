package confsync

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTokenFile writes token to a new file and returns its path.
func writeTokenFile(tb testing.TB, token string) (path string) {
	tb.Helper()

	path = filepath.Join(tb.TempDir(), "token")
	require.NoError(tb, os.WriteFile(path, []byte(token), 0o600))

	return path
}

// setEnv sets the environment variables of the package.  A variable that is
// not in env is set to the empty value.
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()

	for _, name := range []string{EnvRole, EnvTokenFile, EnvAddr, EnvMainURL, EnvInterval} {
		t.Setenv(name, env[name])
	}
}

func TestConfigFromEnv(t *testing.T) {
	// No t.Parallel, because the test sets environment variables.

	tokenFile := writeTokenFile(t, "  "+testToken+"\n")

	t.Run("off", func(t *testing.T) {
		setEnv(t, map[string]string{EnvTokenFile: tokenFile, EnvAddr: "127.0.0.1:0"})

		conf, err := ConfigFromEnv()
		require.NoError(t, err)
		assert.Nil(t, conf)
	})

	t.Run("main", func(t *testing.T) {
		setEnv(t, map[string]string{
			EnvRole:      RoleMain,
			EnvTokenFile: tokenFile,
			EnvAddr:      "0.0.0.0:9618",
		})

		conf, err := ConfigFromEnv()
		require.NoError(t, err)
		require.NotNil(t, conf)

		assert.Equal(t, RoleMain, conf.Role)
		assert.Equal(t, testToken, conf.Token, "the white space around the token is removed")
		assert.Equal(t, "0.0.0.0:9618", conf.Addr)
	})

	t.Run("follower", func(t *testing.T) {
		setEnv(t, map[string]string{
			EnvRole:      RoleFollower,
			EnvTokenFile: tokenFile,
			EnvMainURL:   "http://beacon:9618/",
			EnvInterval:  "45s",
		})

		conf, err := ConfigFromEnv()
		require.NoError(t, err)
		require.NotNil(t, conf)

		assert.Equal(t, RoleFollower, conf.Role)
		assert.Equal(t, "http://beacon:9618", conf.MainURL.String())
		assert.Equal(t, 45*time.Second, conf.Interval)
	})

	t.Run("follower_default_interval", func(t *testing.T) {
		setEnv(t, map[string]string{
			EnvRole:      RoleFollower,
			EnvTokenFile: tokenFile,
			EnvMainURL:   "https://beacon.example:9618",
		})

		conf, err := ConfigFromEnv()
		require.NoError(t, err)
		assert.Equal(t, DefaultInterval, conf.Interval)
	})
}

func TestConfigFromEnv_bad(t *testing.T) {
	// No t.Parallel, because the test sets environment variables.

	tokenFile := writeTokenFile(t, testToken)
	shortTokenFile := writeTokenFile(t, strings.Repeat("x", MinTokenLen-1))

	followerEnv := func(mainURL, interval string) (env map[string]string) {
		return map[string]string{
			EnvRole:      RoleFollower,
			EnvTokenFile: tokenFile,
			EnvMainURL:   mainURL,
			EnvInterval:  interval,
		}
	}

	testCases := []struct {
		env        map[string]string
		name       string
		wantErrMsg string
	}{{
		name:       "bad_role",
		env:        map[string]string{EnvRole: "primary", EnvTokenFile: tokenFile},
		wantErrMsg: `DNSHOME_SYNC_ROLE: bad role "primary"`,
	}, {
		name:       "no_token_file",
		env:        map[string]string{EnvRole: RoleMain, EnvAddr: "127.0.0.1:0"},
		wantErrMsg: "DNSHOME_SYNC_TOKEN_FILE: must be set",
	}, {
		name: "token_file_missing",
		env: map[string]string{
			EnvRole:      RoleMain,
			EnvTokenFile: filepath.Join(t.TempDir(), "none"),
			EnvAddr:      "127.0.0.1:0",
		},
		wantErrMsg: "DNSHOME_SYNC_TOKEN_FILE: reading token",
	}, {
		name:       "short_token",
		env:        map[string]string{EnvRole: RoleMain, EnvTokenFile: shortTokenFile, EnvAddr: ":0"},
		wantErrMsg: "token has 31 bytes, want at least 32",
	}, {
		name:       "main_no_addr",
		env:        map[string]string{EnvRole: RoleMain, EnvTokenFile: tokenFile},
		wantErrMsg: "DNSHOME_SYNC_ADDR: must be set",
	}, {
		name:       "follower_no_url",
		env:        followerEnv("", ""),
		wantErrMsg: "DNSHOME_SYNC_MAIN_URL: must be set",
	}, {
		name:       "follower_url_no_scheme",
		env:        followerEnv("beacon:9618", ""),
		wantErrMsg: "DNSHOME_SYNC_MAIN_URL: bad url",
	}, {
		name:       "follower_url_with_path",
		env:        followerEnv("http://beacon:9618/sync/v1/bundle", ""),
		wantErrMsg: "want only scheme, host, and port",
	}, {
		name:       "follower_url_with_password",
		env:        followerEnv("http://user:pass@beacon:9618", ""),
		wantErrMsg: "want only scheme, host, and port",
	}, {
		name:       "follower_bad_interval",
		env:        followerEnv("http://beacon:9618", "soon"),
		wantErrMsg: "DNSHOME_SYNC_INTERVAL:",
	}, {
		name:       "follower_interval_too_short",
		env:        followerEnv("http://beacon:9618", "1s"),
		wantErrMsg: "1s is out of range",
	}, {
		name:       "follower_interval_too_long",
		env:        followerEnv("http://beacon:9618", "2h"),
		wantErrMsg: "2h0m0s is out of range",
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)

			conf, err := ConfigFromEnv()
			require.Error(t, err)
			assert.Nil(t, conf)
			assert.ErrorContains(t, err, tc.wantErrMsg)
			assert.NotContains(t, err.Error(), testToken, "an error must not show the token")
		})
	}
}

func TestStartFromEnv(t *testing.T) {
	// No t.Parallel, because the test sets environment variables.

	ctx := testutil.ContextWithTimeout(t, testTimeout)
	api := newFakeAPI(100)

	t.Run("off", func(t *testing.T) {
		setEnv(t, nil)

		require.NotPanics(t, func() { StartFromEnv(ctx, testLogger, api) })
	})

	t.Run("bad_settings", func(t *testing.T) {
		setEnv(t, map[string]string{EnvRole: RoleMain})

		// The DNS server must continue without the synchronization.
		require.NotPanics(t, func() { StartFromEnv(ctx, testLogger, api) })
	})

	t.Run("address_in_use", func(t *testing.T) {
		srv, _ := startTestMain(t, api, testVersion)
		setEnv(t, map[string]string{
			EnvRole:      RoleMain,
			EnvTokenFile: writeTokenFile(t, testToken),
			EnvAddr:      srv.Addr().String(),
		})

		require.NotPanics(t, func() { StartFromEnv(ctx, testLogger, api) })
	})
}

func TestLocalAPI_do(t *testing.T) {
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

	api := newLocalAPI(h)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	resp, err := api.do(ctx, http.MethodGet, "/ok", nil)
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(resp))
	assert.Empty(t, gotContentType, "a request without a body has no content type")
	assert.Equal(t, "127.0.0.1:0", gotRemoteAddr)

	resp, err = api.do(ctx, http.MethodPost, "/ok", map[string]int{"b": 2})
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(resp))
	assert.Equal(t, "application/json", gotContentType)
	assert.JSONEq(t, `{"b":2}`, gotBody)

	resp, err = api.do(ctx, http.MethodGet, "/empty", nil)
	require.NoError(t, err)
	assert.Empty(t, resp)

	_, err = api.do(ctx, http.MethodGet, "/redirect", nil)
	assert.ErrorContains(t, err, "GET /redirect: status 302")

	_, err = api.do(ctx, http.MethodPut, "/bad", nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "PUT /bad: status 400: eee")
	assert.Less(t, len(err.Error()), 260, "a long response is cut in the error")

	_, err = api.do(ctx, http.MethodPost, "/ok", make(chan int))
	assert.ErrorContains(t, err, "encoding request")
}
