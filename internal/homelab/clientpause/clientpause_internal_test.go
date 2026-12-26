package clientpause

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTokenFile writes a file with the token and returns its path.
func writeTokenFile(tb testing.TB, token string) (path string) {
	tb.Helper()

	path = filepath.Join(tb.TempDir(), "token")
	require.NoError(tb, os.WriteFile(path, []byte(token+"\n"), 0o600))

	return path
}

// setEnv sets the environment variables of the package for the test.  Variables
// that are not in env are set to an empty string.
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()

	for _, name := range []string{EnvAddr, EnvTokenFile, EnvStateFile, envSyncRole} {
		t.Setenv(name, env[name])
	}
}

func TestConfigFromEnv(t *testing.T) {
	setEnv(t, nil)

	c, err := ConfigFromEnv()
	require.NoError(t, err)
	assert.Nil(t, c, "off without the address")

	tokenFile := writeTokenFile(t, testToken)
	stateFile := filepath.Join(t.TempDir(), "pauses.json")

	setEnv(t, map[string]string{
		EnvAddr:      "127.0.0.1:9619",
		EnvTokenFile: tokenFile,
		EnvStateFile: stateFile,
		envSyncRole:  "main",
	})

	c, err = ConfigFromEnv()
	require.NoError(t, err)
	assert.Equal(t, &Config{Addr: "127.0.0.1:9619", Token: testToken, StateFile: stateFile}, c)
}

func TestConfigFromEnv_bad(t *testing.T) {
	tokenFile := writeTokenFile(t, testToken)
	stateFile := filepath.Join(t.TempDir(), "pauses.json")

	testCases := []struct {
		env     map[string]string
		name    string
		wantErr string
	}{{
		env:     map[string]string{EnvAddr: "127.0.0.1:9619", EnvTokenFile: tokenFile, EnvStateFile: stateFile, envSyncRole: "follower"},
		name:    "follower",
		wantErr: "a follower cannot pause clients",
	}, {
		env:     map[string]string{EnvAddr: "no-port", EnvTokenFile: tokenFile, EnvStateFile: stateFile},
		name:    "bad_addr",
		wantErr: EnvAddr,
	}, {
		env:     map[string]string{EnvAddr: "127.0.0.1:9619", EnvStateFile: stateFile},
		name:    "no_token_file",
		wantErr: EnvTokenFile + ": must be set",
	}, {
		env:     map[string]string{EnvAddr: "127.0.0.1:9619", EnvTokenFile: tokenFile + ".none", EnvStateFile: stateFile},
		name:    "token_file_missing",
		wantErr: "reading token",
	}, {
		env:     map[string]string{EnvAddr: "127.0.0.1:9619", EnvTokenFile: writeTokenFile(t, "short"), EnvStateFile: stateFile},
		name:    "short_token",
		wantErr: "token has 5 bytes, want at least 32",
	}, {
		env:     map[string]string{EnvAddr: "127.0.0.1:9619", EnvTokenFile: tokenFile},
		name:    "no_state_file",
		wantErr: EnvStateFile,
	}, {
		env:     map[string]string{EnvAddr: "127.0.0.1:9619", EnvTokenFile: tokenFile, EnvStateFile: "pauses.json"},
		name:    "relative_state_file",
		wantErr: "is not an absolute path",
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)

			c, err := ConfigFromEnv()
			require.ErrorContains(t, err, tc.wantErr)
			assert.Nil(t, c)
		})
	}
}

func TestStartFromEnv(t *testing.T) {
	api := newFakeAPI(t, testTV)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// Off, and bad settings: the server continues.
	setEnv(t, nil)
	require.NotPanics(t, func() { StartFromEnv(ctx, testLogger, api) })

	setEnv(t, map[string]string{EnvAddr: "127.0.0.1:0"})
	require.NotPanics(t, func() { StartFromEnv(ctx, testLogger, api) })

	// On, with a damaged state file and then with a port that is in use.
	stateFile := filepath.Join(t.TempDir(), "pauses.json")
	require.NoError(t, os.WriteFile(stateFile, []byte(`{`), 0o600))

	m, _, _ := newTestManager(t, api)
	used := startTestServer(t, m)

	for _, addr := range []string{"127.0.0.1:0", used[len("http://"):]} {
		setEnv(t, map[string]string{
			EnvAddr:      addr,
			EnvTokenFile: writeTokenFile(t, testToken),
			EnvStateFile: stateFile,
		})

		require.NotPanics(t, func() { StartFromEnv(ctx, testLogger, api) })
	}

	assert.FileExists(t, stateFile+".bad")

	// The server of the first address serves until the context is done.  Its
	// port is not known here, so only make sure that the fake API got no call
	// that changes a client.
	assert.Zero(t, api.updateCount())
}
