package clientpause

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Settings of the client of the tests during a pause.
const testTVPaused = `{
	"name": "TV",
	"ids": ["192.0.2.6"],
	"use_global_settings": false,
	"filtering_enabled": false,
	"parental_enabled": false,
	"safebrowsing_enabled": false,
	"safe_search": {"enabled": false},
	"use_global_blocked_services": false,
	"blocked_services": [],
	"blocked_services_schedule": {"time_zone": "Asia/Kolkata"},
	"tags": ["device_tv"],
	"upstreams": []
}`

// Settings of a second client that uses the settings of the server.
const testTablet = `{"name": "Tablet", "ids": ["192.0.2.7"], "use_global_settings": true,
	"filtering_enabled": false, "use_global_blocked_services": true, "blocked_services": []}`

func TestManager_Pause(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV, testTablet)
	m, clock, path := newTestManager(t, api)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	info, err := m.Pause(ctx, "TV", 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, Info{Until: testStart.Add(10 * time.Minute), Name: "TV", MinutesLeft: 10}, info)
	assert.JSONEq(t, testTVPaused, api.client(t, "TV"))
	assert.JSONEq(t, testTablet, api.client(t, "Tablet"), "another client is not changed")

	// The state file has the settings from before the pause, without the
	// members that are not settings.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"tiktok"`)
	assert.NotContains(t, string(data), "whois_info")

	stat, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), stat.Mode().Perm())

	// A second call for the same client only sets a new end.
	clock.add(4 * time.Minute)

	info, err = m.Pause(ctx, "TV", 30*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, testStart.Add(34*time.Minute), info.Until)
	assert.Equal(t, 30, info.MinutesLeft)
	assert.Equal(t, 1, api.updateCount(), "the client is not changed again")

	clock.add(90 * time.Second)
	assert.Equal(t, []Info{{Until: testStart.Add(34 * time.Minute), Name: "TV", MinutesLeft: 29}}, m.List())

	// A client that uses the settings of the server gets its own, all off.
	_, err = m.Pause(ctx, "Tablet", time.Minute)
	require.NoError(t, err)
	assert.Contains(t, api.client(t, "Tablet"), `"use_global_settings":false`)
	assert.Len(t, m.List(), 2)
	assert.Equal(t, "TV", m.List()[0].Name, "the list is sorted by name")

	// The end by a call puts the settings back.
	require.NoError(t, m.Resume(ctx, "TV"))
	assert.JSONEq(t, testTV, api.client(t, "TV"))
	assert.Len(t, m.List(), 1)

	require.NoError(t, m.Resume(ctx, "Tablet"))
	assert.JSONEq(t, testTablet, api.client(t, "Tablet"))
	assert.Empty(t, m.List())

	assert.ErrorIs(t, m.Resume(ctx, "TV"), ErrNotPaused)
}

func TestManager_Pause_errors(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV)
	m, _, path := newTestManager(t, api)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// No client has the name: nothing is changed and nothing is written.
	_, err := m.Pause(ctx, "Fridge", time.Minute)
	require.ErrorIs(t, err, ErrNoClient)
	assert.Zero(t, api.updateCount())
	assert.NoFileExists(t, path)

	// The server refuses the change: no pause is kept.
	api.change(func() { api.refuse = true })

	_, err = m.Pause(ctx, "TV", time.Minute)
	require.ErrorContains(t, err, "refused by the test")
	assert.Empty(t, m.List())
	assert.JSONEq(t, testTV, api.client(t, "TV"))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(data), `"TV"`)

	// The server refuses to put the settings back: the pause stays, so that
	// the loop tries again.
	api.change(func() { api.refuse = false })

	_, err = m.Pause(ctx, "TV", time.Minute)
	require.NoError(t, err)

	api.change(func() { api.refuse = true })
	require.ErrorContains(t, m.Resume(ctx, "TV"), "refused by the test")
	assert.Len(t, m.List(), 1)

	// The server does not answer.
	api.change(func() { api.notReady = true })

	_, err = m.Pause(ctx, "TV2", time.Minute)
	assert.ErrorContains(t, err, "status 302")

	// The state file cannot be written.
	api.change(func() { api.refuse, api.notReady = false, false })
	require.NoError(t, m.Resume(ctx, "TV"))

	m.path = path + "/not-a-directory/pauses.json"

	_, err = m.Pause(ctx, "TV", time.Minute)
	require.ErrorContains(t, err, "writing the state")
	assert.JSONEq(t, testTV, api.client(t, "TV"), "the client is not changed without the file")
	assert.Empty(t, m.List())
}

func TestManager_endDue(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV, testTablet)
	m, clock, _ := newTestManager(t, api)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	assert.Equal(t, maxWait, m.endDue(ctx), "no pauses")

	_, err := m.Pause(ctx, "TV", 10*time.Minute)
	require.NoError(t, err)

	_, err = m.Pause(ctx, "Tablet", 30*time.Minute)
	require.NoError(t, err)

	// Before the first end: nothing happens.
	clock.add(9 * time.Minute)
	assert.Equal(t, time.Minute, m.endDue(ctx))
	assert.JSONEq(t, testTVPaused, api.client(t, "TV"))

	// At the end of the first pause, the server refuses.
	clock.add(time.Minute)
	api.change(func() { api.refuse = true })

	assert.Equal(t, retryInterval, m.endDue(ctx))
	assert.Len(t, m.List(), 2)
	assert.Zero(t, m.List()[0].MinutesLeft, "a pause that is over shows no time left")

	// The server is in its setup again: no call, try again soon.
	updates := api.updateCount()
	api.change(func() { api.refuse, api.notReady = false, true })

	assert.Equal(t, retryInterval, m.endDue(ctx))
	assert.Equal(t, updates, api.updateCount())

	// The server is in its start: it answers, but it does not have the routes
	// for the clients yet.  This is not an error.
	api.change(func() { api.notReady, api.noClientRoutes = false, true })

	assert.Equal(t, retryInterval, m.endDue(ctx))
	assert.Equal(t, updates, api.updateCount())
	assert.Equal(t, uint64(1), m.restoreErrors, "only the refusal is an error")

	// The next try puts the settings back.
	api.change(func() { api.noClientRoutes = false })

	assert.Equal(t, 20*time.Minute, m.endDue(ctx))
	assert.JSONEq(t, testTV, api.client(t, "TV"))
	assert.Equal(t, []Info{{Until: testStart.Add(30 * time.Minute), Name: "Tablet", MinutesLeft: 20}}, m.List())

	b := &strings.Builder{}
	m.writeMetrics(b)
	assert.Equal(t, `# HELP dnshome_clientpause_active Clients with a running pause of the blocking.
# TYPE dnshome_clientpause_active gauge
dnshome_clientpause_active 1
# HELP dnshome_clientpause_started_total Pauses that were started.
# TYPE dnshome_clientpause_started_total counter
dnshome_clientpause_started_total 2
# HELP dnshome_clientpause_ended_total Pauses that were ended, at their time or by a call.
# TYPE dnshome_clientpause_ended_total counter
dnshome_clientpause_ended_total 1
# HELP dnshome_clientpause_restore_errors_total Errors while the settings of a client were put back.
# TYPE dnshome_clientpause_restore_errors_total counter
dnshome_clientpause_restore_errors_total 1
`, b.String())
}

// TestManager_restart makes sure that a client does not stay without blocking
// when the server stops during a pause.
func TestManager_restart(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV, testTablet)
	m, clock, path := newTestManager(t, api)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	_, err := m.Pause(ctx, "TV", 10*time.Minute)
	require.NoError(t, err)

	_, err = m.Pause(ctx, "Tablet", 30*time.Minute)
	require.NoError(t, err)

	// The server is off for 15 minutes.  The first pause ends in that time.
	clock.add(15 * time.Minute)

	m2, err := NewManager(testLogger, localapi.New(api), path, clock.Now)
	require.NoError(t, err)
	require.Len(t, m2.List(), 2)

	assert.Equal(t, 15*time.Minute, m2.endDue(ctx))
	assert.JSONEq(t, testTV, api.client(t, "TV"))
	assert.Contains(t, api.client(t, "Tablet"), `"use_global_settings":false`)

	clock.add(15 * time.Minute)
	assert.Equal(t, maxWait, m2.endDue(ctx))
	assert.JSONEq(t, testTablet, api.client(t, "Tablet"))

	// The file now has no pauses.
	m3, err := NewManager(testLogger, localapi.New(api), path, clock.Now)
	require.NoError(t, err)
	assert.Empty(t, m3.List())
}

func TestManager_restore_changedClient(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV, testTablet)
	m, _, _ := newTestManager(t, api)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// The client gets a new name during the pause.  The settings go back to
	// the client with the same identifiers, and the new name stays.
	_, err := m.Pause(ctx, "TV", time.Minute)
	require.NoError(t, err)

	api.change(func() { api.clients[api.index("TV")]["name"] = []byte(`"Living room TV"`) })

	require.NoError(t, m.Resume(ctx, "TV"))
	assert.JSONEq(t, strings.Replace(testTV, `"TV"`, `"Living room TV"`, 1), api.client(t, "Living room TV"))
	assert.Empty(t, m.List())

	// The client is removed during the pause.  There is nothing to put back.
	_, err = m.Pause(ctx, "Tablet", time.Minute)
	require.NoError(t, err)

	api.change(func() { api.clients = api.clients[:1] })
	updates := api.updateCount()

	require.NoError(t, m.Resume(ctx, "Tablet"))
	assert.Equal(t, updates, api.updateCount())
	assert.Empty(t, m.List())
}

func TestNewManager_badFile(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		content string
		wantErr string
	}{{
		name:    "not_json",
		content: `{`,
		wantErr: "decoding",
	}, {
		name:    "other_version",
		content: `{"version": 2, "pauses": []}`,
		wantErr: "version 2, want 1",
	}, {
		name:    "no_name",
		content: `{"version": 1, "pauses": [{"saved": {}, "until": "2026-01-01T00:00:00Z"}]}`,
		wantErr: "without a name",
	}, {
		name:    "no_settings",
		content: `{"version": 1, "pauses": [{"name": "TV", "until": "2026-01-01T00:00:00Z"}]}`,
		wantErr: "without a name or without settings",
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			api := newFakeAPI(t, testTV)
			_, clock, path := newTestManager(t, api)
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))

			m, err := NewManager(testLogger, localapi.New(api), path, clock.Now)
			require.ErrorContains(t, err, tc.wantErr)
			require.NotNil(t, m)
			assert.Empty(t, m.List())

			// The damaged file is kept under another name, and new pauses work.
			assert.NoFileExists(t, path)
			assert.FileExists(t, path+".bad")

			ctx := testutil.ContextWithTimeout(t, testTimeout)
			_, err = m.Pause(ctx, "TV", time.Minute)
			require.NoError(t, err)
			assert.FileExists(t, path)
		})
	}

	// A path that is a directory cannot be read.
	api := newFakeAPI(t)
	m, err := NewManager(testLogger, localapi.New(api), t.TempDir(), newTestClock().Now)
	require.ErrorContains(t, err, "reading")
	assert.NotNil(t, m)
}

func TestManager_run(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(t, testTV)
	clock := newTestClock()
	m, err := NewManager(testLogger, localapi.New(api), t.TempDir()+"/pauses.json", clock.Now)
	require.NoError(t, err)

	ctx := testutil.ContextWithTimeout(t, testTimeout)
	done := make(chan struct{})
	go func() {
		defer close(done)

		m.run(ctx)
	}()

	_, err = m.Pause(ctx, "TV", time.Minute)
	require.NoError(t, err)

	// The loop sleeps for the time of the real clock, so end the pause by the
	// clock of the test and wake the loop.
	clock.add(2 * time.Minute)
	m.wakeLoop()

	require.Eventually(t, func() (ok bool) { return len(m.List()) == 0 }, testTimeout, 5*time.Millisecond)
	assert.JSONEq(t, testTV, api.client(t, "TV"))
}

func TestPausedSettings_bad(t *testing.T) {
	t.Parallel()

	_, _, err := pausedSettings([]byte(`[`))
	require.ErrorContains(t, err, "decoding client")

	_, err = clientIDs([]byte(`[`))
	require.ErrorContains(t, err, "decoding saved settings")

	_, err = withName([]byte(`[`), "TV")
	assert.ErrorContains(t, err, "decoding saved settings")
}
