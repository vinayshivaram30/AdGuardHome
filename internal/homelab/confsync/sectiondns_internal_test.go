package confsync

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeepDNSMember(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"upstream_dns_file",
		"protection_enabled",
		"protection_disabled_until",
		"default_local_ptr_upstreams",
	} {
		assert.False(t, keepDNSMember(name), name)
	}

	for _, name := range []string{"upstream_dns", "ratelimit", "cache_size", "blocking_mode"} {
		assert.True(t, keepDNSMember(name), name)
	}
}

func TestDNSSettingsSection(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, st := newTestPair(t)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// Each server has members of its own.  They are not a difference.
	followerAPI.setDNS("upstream_dns_file", fmt.Sprintf("%q", testUpstreamFile))
	followerAPI.setDNS("default_local_ptr_upstreams", `["198.51.100.53"]`)

	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundUnchanged, res)
	assert.Zero(t, followerAPI.writeCount())

	// The bundle does not have the members that are not synchronized.
	state := readSection(t, mainAPI, "dns_settings")
	assert.NotContains(t, state, "upstream_dns_file")
	assert.NotContains(t, state, "protection")
	assert.NotContains(t, state, "default_local_ptr_upstreams")
	assert.Contains(t, state, `"ratelimit":20`)

	// A change on the main server reaches the follower.
	mainAPI.setDNS("ratelimit", `0`)
	mainAPI.setDNS("upstream_dns", `["https://dns10.quad9.net/dns-query","tls://one.one.one.one"]`)
	mainAPI.setDNS("cache_size", `8388608`)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
	assert.Equal(t, `0`, followerAPI.getDNS("ratelimit"))
	assert.Equal(t, []string{pathDNSConfig}, followerAPI.writePaths(0), "one call for the section")

	// The members of the follower itself are as before.
	assert.Equal(t, fmt.Sprintf("%q", testUpstreamFile), followerAPI.getDNS("upstream_dns_file"))
	assert.Equal(t, `["198.51.100.53"]`, followerAPI.getDNS("default_local_ptr_upstreams"))

	// A change by hand on the follower is put back.
	followerAPI.setDNS("ratelimit", `50`)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	assert.Equal(t, `0`, followerAPI.getDNS("ratelimit"))

	// A refusal is an error of the section only.
	mainAPI.setDNS("ratelimit", `30`)
	followerAPI.change(func() { followerAPI.refuse["dns_settings"] = true })

	res, err = f.sync(ctx)
	require.Error(t, err)
	assert.Equal(t, roundFailed, res)
	assert.ErrorContains(t, err, `section "dns_settings"`)
	assert.Equal(t, `0`, followerAPI.getDNS("ratelimit"))
	assert.Equal(t, uint64(1), st.sectionErrors["dns_settings"])

	// A server that says yes but changes nothing is found by the check.
	followerAPI.change(func() {
		followerAPI.refuse["dns_settings"] = false
		followerAPI.ignore["dns_settings"] = true
	})

	_, err = f.sync(ctx)
	assert.ErrorContains(t, err, "still differ after applying")
}

// TestDNSSettingsSection_unusedAddresses makes sure that old addresses of a
// mode that is off are not a difference.  The real server keeps them when the
// mode goes off, and does not take them from a request while the mode is off,
// so a follower could never get them.
func TestDNSSettingsSection_unusedAddresses(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, st := newTestPair(t)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	// The main server had the modes on at some time before.
	mainAPI.setDNS("blocking_ipv4", `"192.0.2.99"`)
	mainAPI.setDNS("blocking_ipv6", `"2001:db8::99"`)
	mainAPI.setDNS("edns_cs_custom_ip", `"198.51.100.7"`)

	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundUnchanged, res)
	assert.Zero(t, followerAPI.writeCount())

	state := readSection(t, mainAPI, "dns_settings")
	assert.NotContains(t, state, "blocking_ipv4")
	assert.NotContains(t, state, "blocking_ipv6")
	assert.NotContains(t, state, "edns_cs_custom_ip")

	// The modes go on: now the addresses are settings.
	mainAPI.setDNS("blocking_mode", `"custom_ip"`)
	mainAPI.setDNS("edns_cs_use_custom", ` true `)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
	assert.Equal(t, `"192.0.2.99"`, followerAPI.getDNS("blocking_ipv4"))
	assert.Equal(t, `"2001:db8::99"`, followerAPI.getDNS("blocking_ipv6"))
	assert.Equal(t, `"198.51.100.7"`, followerAPI.getDNS("edns_cs_custom_ip"))

	// The modes go off, and the main server gets other old addresses.
	mainAPI.setDNS("blocking_mode", `"default"`)
	mainAPI.setDNS("edns_cs_use_custom", `false`)
	mainAPI.setDNS("blocking_ipv4", `"192.0.2.1"`)
	mainAPI.setDNS("edns_cs_custom_ip", `"198.51.100.1"`)

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
	assert.Equal(t, `"192.0.2.99"`, followerAPI.getDNS("blocking_ipv4"), "kept, like the real server")

	res, err = f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundUnchanged, res)
	assert.Zero(t, st.sectionErrors["dns_settings"])
}

// TestDNSSettingsSection_apply_forbiddenMembers makes sure that a bundle from
// the network can never set the members that are not synchronized.
func TestDNSSettingsSection_apply_forbiddenMembers(t *testing.T) {
	t.Parallel()

	followerAPI := newFakeAPI(200)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	want := json.RawMessage(`{
		"ratelimit": 5,
		"upstream_dns_file": "/etc/shadow",
		"protection_enabled": false,
		"protection_disabled_until": "2030-01-01T00:00:00Z",
		"default_local_ptr_upstreams": ["203.0.113.1"]
	}`)

	// The fake API refuses the call if it gets one of the members.
	err := dnsSettingsSection{}.apply(ctx, localapi.New(followerAPI), want, nil)
	require.NoError(t, err)

	assert.Equal(t, `5`, followerAPI.getDNS("ratelimit"))
	assert.Equal(t, `""`, followerAPI.getDNS("upstream_dns_file"))
	assert.Equal(t, testDefaultLocalPTRs, followerAPI.getDNS("default_local_ptr_upstreams"))
	assert.JSONEq(t, `{"enabled":true}`, readSection(t, followerAPI, "protection"))

	err = dnsSettingsSection{}.apply(ctx, localapi.New(followerAPI), json.RawMessage(`[1]`), nil)
	assert.ErrorContains(t, err, "decoding the dns settings")
}

func TestProtectionState_effective(t *testing.T) {
	t.Parallel()

	now := testStart
	past, soon, later := now.Add(-time.Second), now.Add(500*time.Microsecond), now.Add(time.Minute)

	testCases := []struct {
		name     string
		in       protectionState
		want     protectionState
		wantLeft time.Duration
	}{{
		name: "on",
		in:   protectionState{Enabled: true},
		want: protectionState{Enabled: true},
	}, {
		name: "on_with_old_end",
		in:   protectionState{Enabled: true, DisabledUntil: &later},
		want: protectionState{Enabled: true},
	}, {
		name: "off_without_end",
		in:   protectionState{},
		want: protectionState{},
	}, {
		name:     "pause",
		in:       protectionState{DisabledUntil: &later},
		want:     protectionState{DisabledUntil: &later},
		wantLeft: time.Minute,
	}, {
		name: "pause_over",
		in:   protectionState{DisabledUntil: &past},
		want: protectionState{Enabled: true},
	}, {
		// Zero milliseconds mean no end for the API, so less than one
		// millisecond must be the end of the pause.
		name: "pause_under_one_millisecond",
		in:   protectionState{DisabledUntil: &soon},
		want: protectionState{Enabled: true},
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, tc.in.effective(now))
			assert.Equal(t, tc.wantLeft, tc.in.effective(now).pauseLeft(now))
		})
	}
}

func TestProtectionSection_same(t *testing.T) {
	t.Parallel()

	now := testStart
	s := protectionSection{now: func() (tm time.Time) { return now }}

	state := func(enabled bool, until time.Duration) (data json.RawMessage) {
		st := protectionState{Enabled: enabled}
		if until != 0 {
			end := now.Add(until)
			st.DisabledUntil = &end
		}

		data, err := json.Marshal(st)
		require.NoError(t, err)

		return data
	}

	testCases := []struct {
		name string
		want json.RawMessage
		have json.RawMessage
		same assert.BoolAssertionFunc
	}{{
		name: "both_on",
		want: state(true, 0),
		have: state(true, 0),
		same: assert.True,
	}, {
		name: "on_and_off",
		want: state(true, 0),
		have: state(false, 0),
		same: assert.False,
	}, {
		name: "both_off_without_end",
		want: state(false, 0),
		have: state(false, 0),
		same: assert.True,
	}, {
		name: "pause_and_off_without_end",
		want: state(false, time.Minute),
		have: state(false, 0),
		same: assert.False,
	}, {
		name: "pauses_near",
		want: state(false, time.Minute),
		have: state(false, time.Minute+protectionTolerance),
		same: assert.True,
	}, {
		name: "pauses_far",
		want: state(false, time.Minute),
		have: state(false, time.Minute+protectionTolerance+time.Millisecond),
		same: assert.False,
	}, {
		name: "pause_over_and_on",
		want: state(false, -time.Second),
		have: state(true, 0),
		same: assert.True,
	}, {
		name: "pause_and_on",
		want: state(false, time.Minute),
		have: state(true, 0),
		same: assert.False,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			same, err := s.same(tc.want, tc.have)
			require.NoError(t, err)
			tc.same(t, same)

			// The rule has no direction.
			same, err = s.same(tc.have, tc.want)
			require.NoError(t, err)
			tc.same(t, same)
		})
	}

	_, err := s.same(json.RawMessage(`[`), state(true, 0))
	assert.ErrorContains(t, err, "decoding the protection state")

	_, err = s.same(state(true, 0), json.RawMessage(`[`))
	assert.ErrorContains(t, err, "decoding the protection state")
}

func TestProtectionSection(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, _ := newTestPair(t)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	requireRound := func(want string) {
		t.Helper()

		res, err := f.sync(ctx)
		require.NoError(t, err)
		require.Equal(t, want, res)
		requireSameState(t, mainAPI, followerAPI)
	}

	requireRound(roundUnchanged)

	// A pause on the main server starts the same pause on the follower.
	mainAPI.setProtection(false, 10*time.Minute)
	requireRound(roundApplied)
	assert.Equal(t, []string{pathProtection}, followerAPI.writePaths(0))

	var mainUntil, followerUntil time.Time
	mainAPI.change(func() { mainUntil = *mainAPI.disabledUntil })
	followerAPI.change(func() { followerUntil = *followerAPI.disabledUntil })
	assert.WithinDuration(t, mainUntil, followerUntil, time.Second)

	// The end of the pause is a fixed time: later rounds change nothing.
	requireRound(roundUnchanged)
	requireRound(roundUnchanged)
	assert.Equal(t, 1, followerAPI.writeCount())

	// Protection on again before the end of the pause.
	mainAPI.setProtection(true, 0)
	requireRound(roundApplied)
	assert.JSONEq(t, `{"enabled":true}`, readSection(t, followerAPI, "protection"))

	// Protection off without an end.
	mainAPI.setProtection(false, 0)
	requireRound(roundApplied)
	assert.JSONEq(t, `{"enabled":false}`, readSection(t, followerAPI, "protection"))

	// From off without an end to a pause.
	mainAPI.setProtection(false, time.Hour)
	requireRound(roundApplied)

	// A pause by hand on the follower is put back.
	followerAPI.setProtection(true, 0)
	requireRound(roundApplied)
	requireRound(roundUnchanged)
}

// TestProtectionSection_pauseOver makes sure that the end of a pause needs no
// call: each server sets its protection to on by itself.
func TestProtectionSection_pauseOver(t *testing.T) {
	t.Parallel()

	now := testStart
	clock := func() (tm time.Time) { return now }

	mainAPI, followerAPI := newFakeAPI(100), newFakeAPI(200)
	mainAPI.now, followerAPI.now = clock, clock

	s := protectionSection{now: clock}
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	mainAPI.setProtection(false, time.Minute)

	want, err := s.read(ctx, localapi.New(mainAPI))
	require.NoError(t, err)

	have, err := s.read(ctx, localapi.New(followerAPI))
	require.NoError(t, err)

	err = s.apply(ctx, localapi.New(followerAPI), want, have)
	require.NoError(t, err)

	have, err = s.read(ctx, localapi.New(followerAPI))
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(have))

	// The follower gets an old bundle after the end of the pause.  It must
	// not start a pause without an end.
	now = now.Add(2 * time.Minute)

	have, err = s.read(ctx, localapi.New(followerAPI))
	require.NoError(t, err)
	assert.JSONEq(t, `{"enabled":true}`, string(have))

	same, err := s.same(want, have)
	require.NoError(t, err)
	assert.True(t, same)

	err = s.apply(ctx, localapi.New(followerAPI), want, have)
	require.NoError(t, err)

	have, err = s.read(ctx, localapi.New(followerAPI))
	require.NoError(t, err)
	assert.JSONEq(t, `{"enabled":true}`, string(have))

	err = s.apply(ctx, localapi.New(followerAPI), json.RawMessage(`[`), have)
	assert.ErrorContains(t, err, "decoding the protection state")
}

func TestFollower_sync_logSettings(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, _ := newTestPair(t)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	const (
		queryLog = `{"ignored":["noisy.example"],"interval":86400000,"enabled":true,` +
			`"ignored_enabled":true,"anonymize_client_ip":true}`
		statistics = `{"ignored":[],"interval":604800000,"enabled":false,"ignored_enabled":false}`
	)

	mainAPI.set("query_log", queryLog)
	mainAPI.set("statistics", statistics)

	res, err := f.sync(ctx)
	require.NoError(t, err)
	assert.Equal(t, roundApplied, res)
	requireSameState(t, mainAPI, followerAPI)
	assert.JSONEq(t, queryLog, followerAPI.get("query_log"))
	assert.JSONEq(t, statistics, followerAPI.get("statistics"))
	assert.Equal(
		t,
		[]string{"/control/querylog/config/update", "/control/stats/config/update"},
		followerAPI.writePaths(0),
	)
}
