package confsync

import (
	"encoding/json"
	"testing"

	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// URLs of filter lists for tests.
const (
	testListURL      = "https://lists.example/ads.txt"
	testListURL2     = "https://lists.example/trackers.txt"
	testAllowlistURL = "https://lists.example/allow.txt"
)

// syncRound does one round of f and requires the result want.
func syncRound(tb testing.TB, f *follower, want string) {
	tb.Helper()

	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	res, err := f.sync(ctx)
	require.NoError(tb, err)
	require.Equal(tb, want, res)
}

func TestFollower_sync_filterLists(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, _ := newTestPair(t)

	// The identifiers, the update times, and the numbers of rules of the
	// lists differ between the servers.  That is not a difference.
	require.NotEqual(t, mainAPI.lists[0].ID, followerAPI.lists[0].ID)
	syncRound(t, f, roundUnchanged)
	require.Zero(t, followerAPI.writeCount())

	// New lists of both kinds, one of them disabled, a new name, and new
	// settings of the filtering.
	mainAPI.change(func() {
		mainAPI.lists[0].Name = "Default list, new name"
		mainAPI.lists = append(mainAPI.lists, mainAPI.newList("Ads", testListURL))

		disabled := mainAPI.newList("Trackers", testListURL2)
		disabled.Enabled = false
		mainAPI.lists = append(mainAPI.lists, disabled)

		mainAPI.allowlists = append(mainAPI.allowlists, mainAPI.newList("Allow", testAllowlistURL))
		mainAPI.interval = 12
		mainAPI.filteringEnabled = false
	})

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)

	// The lists are handled in the order of their URLs.
	assert.Equal(t, []string{
		"/control/filtering/config",
		// The list "Ads" is new.
		"/control/filtering/add_url",
		// The default list gets its new name.
		"/control/filtering/set_url",
		// The list "Trackers" is new and disabled.  A new list is always
		// enabled, so it needs a second call.
		"/control/filtering/add_url",
		"/control/filtering/set_url",
		// The allowlist.
		"/control/filtering/add_url",
	}, followerAPI.writePaths(0))

	assert.False(t, followerAPI.filteringEnabled)
	assert.Equal(t, 12, followerAPI.interval)
	require.Len(t, followerAPI.lists, 3)
	assert.False(t, followerAPI.lists[2].Enabled)
	require.Len(t, followerAPI.allowlists, 1)
	assert.Greater(t, followerAPI.lists[1].ID, 200, "the follower gives its own identifiers")

	// Nothing changed.
	writes := followerAPI.writeCount()
	syncRound(t, f, roundUnchanged)
	assert.Equal(t, writes, followerAPI.writeCount())

	// A list is removed, one is enabled, and a list with the same URL moves
	// from the blocklists to the allowlists.
	mainAPI.change(func() {
		mainAPI.lists = mainAPI.lists[:2]
		mainAPI.lists[1].Enabled = false
		mainAPI.allowlists = []fakeList{mainAPI.newList("Trackers as allowlist", testListURL2)}
	})

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)
	assert.Equal(t, []string{
		"/control/filtering/remove_url",
		"/control/filtering/set_url",
		"/control/filtering/remove_url",
		"/control/filtering/add_url",
	}, followerAPI.writePaths(writes))
}

func TestFollower_sync_filterLists_unreachable(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, st := newTestPair(t)
	ctx := testutil.ContextWithTimeout(t, testTimeout)

	mainAPI.change(func() {
		mainAPI.lists = append(
			mainAPI.lists,
			mainAPI.newList("Ads", testListURL),
			mainAPI.newList("Trackers", testListURL2),
		)
	})

	// The follower cannot download the first of the two lists.
	followerAPI.change(func() { followerAPI.unreachable[testListURL] = true })

	res, err := f.sync(ctx)
	require.Error(t, err)
	assert.Equal(t, roundFailed, res)
	assert.ErrorContains(t, err, `section "filter_lists": applying`)
	assert.ErrorContains(t, err, "couldn't fetch filter")
	assert.Equal(t, uint64(1), st.sectionErrors["filter_lists"])

	// The other list is there.
	require.Len(t, followerAPI.lists, 2)
	assert.Equal(t, testListURL2, followerAPI.lists[1].URL)

	// The next round gets the first list when it can be downloaded.
	followerAPI.change(func() { delete(followerAPI.unreachable, testListURL) })

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)
}

func TestFollower_sync_filterLists_localFiles(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, _ := newTestPair(t)

	// A list from a file only exists on one machine.  It is not sent and not
	// removed.
	mainAPI.change(func() {
		mainAPI.lists = append(mainAPI.lists, mainAPI.newList("File on main", "/opt/lists/main.txt"))
	})
	followerAPI.change(func() {
		followerAPI.lists = append(
			followerAPI.lists,
			followerAPI.newList("File on follower", "/opt/lists/follower.txt"),
		)
	})

	syncRound(t, f, roundUnchanged)
	assert.Zero(t, followerAPI.writeCount())
	require.Len(t, followerAPI.lists, 2)
	assert.Equal(t, "/opt/lists/follower.txt", followerAPI.lists[1].URL)
	assert.NotContains(t, readSection(t, mainAPI, "filter_lists"), "/opt/lists")
}

func TestFollower_sync_rewrites(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, _ := newTestPair(t)

	mainAPI.change(func() {
		mainAPI.rewritesEnabled = false
		mainAPI.rewrites = []rewrite{
			{Domain: "nas.home.example", Answer: "192.0.2.10", Enabled: true},
			{Domain: "nas.home.example", Answer: "2001:db8::10", Enabled: true},
			{Domain: "*.old.example", Answer: "nas.home.example", Enabled: false},
		}
	})
	followerAPI.change(func() {
		followerAPI.rewrites = []rewrite{
			{Domain: "only-on-follower.example", Answer: "192.0.2.99", Enabled: true},
			// The same rewrite, but with another state.
			{Domain: "*.old.example", Answer: "nas.home.example", Enabled: true},
		}
	})

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)
	assert.False(t, followerAPI.rewritesEnabled)
	assert.ElementsMatch(t, mainAPI.rewrites, followerAPI.rewrites)

	writes := followerAPI.writeCount()
	syncRound(t, f, roundUnchanged)
	assert.Equal(t, writes, followerAPI.writeCount())

	// One answer of a domain with two answers is removed.
	mainAPI.change(func() { mainAPI.rewrites = mainAPI.rewrites[1:] })

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)
	assert.Equal(t, []string{"/control/rewrite/delete"}, followerAPI.writePaths(writes))
	assert.Len(t, followerAPI.rewrites, 2)
}

// newClient returns a client in the form of the API.
func newClient(name string, ids ...string) (c map[string]any) {
	anyIDs := make([]any, 0, len(ids))
	for _, id := range ids {
		anyIDs = append(anyIDs, id)
	}

	return map[string]any{
		"name":                        name,
		"ids":                         anyIDs,
		"use_global_settings":         false,
		"filtering_enabled":           true,
		"use_global_blocked_services": false,
		"blocked_services":            []any{"youtube"},
		"tags":                        []any{},
		"upstreams":                   nil,
		"safe_search":                 map[string]any{"enabled": true, "youtube": true},
	}
}

// clientNames returns the names of the clients of api, in order.
func clientNames(api *fakeAPI) (names []string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	for _, c := range api.clients {
		names = append(names, c["name"].(string))
	}

	return names
}

func TestFollower_sync_clients(t *testing.T) {
	t.Parallel()

	mainAPI, followerAPI, f, _ := newTestPair(t)

	mainAPI.change(func() {
		mainAPI.clients = []map[string]any{
			newClient("TV", "192.0.2.10"),
			newClient("Tablet", "aa:bb:cc:dd:ee:ff", "192.0.2.11"),
		}
	})
	followerAPI.change(func() {
		changed := newClient("TV", "192.0.2.10")
		changed["blocked_services"] = []any{}

		followerAPI.clients = []map[string]any{
			// Has an identifier that a client of the main server needs.
			newClient("Only on follower", "192.0.2.11"),
			changed,
		}
	})

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)
	assert.ElementsMatch(t, []string{"TV", "Tablet"}, clientNames(followerAPI))
	assert.Equal(t, []string{
		// All removals come first: the client that is not on the main server
		// and the client that has changed.
		"/control/clients/delete",
		"/control/clients/delete",
		"/control/clients/add",
		"/control/clients/add",
	}, followerAPI.writePaths(0))

	// The data that a server adds to a client in its answers is different on
	// each server.  That is not a difference.
	writes := followerAPI.writeCount()
	syncRound(t, f, roundUnchanged)
	assert.Equal(t, writes, followerAPI.writeCount())
	assert.NotContains(t, readSection(t, followerAPI, "clients"), "whois_info")
	assert.NotContains(t, readSection(t, followerAPI, "clients"), "seen-on-this-server")

	// Two clients exchange their identifiers.  The server refuses that when
	// it is done as two updates.
	mainAPI.change(func() {
		mainAPI.clients = []map[string]any{
			newClient("TV", "aa:bb:cc:dd:ee:ff", "192.0.2.11"),
			newClient("Tablet", "192.0.2.10"),
		}
	})

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)

	// All clients are removed.
	mainAPI.change(func() { mainAPI.clients = nil })

	syncRound(t, f, roundApplied)
	requireSameState(t, mainAPI, followerAPI)
	assert.Empty(t, clientNames(followerAPI))
}

func TestDecodeClients(t *testing.T) {
	t.Parallel()

	clients, err := decodeClients(json.RawMessage(`[{"name":"b","ids":["1"]},{"name":"a"}]`))
	require.NoError(t, err)
	require.Len(t, clients, 2)
	assert.Equal(t, "b", clients[0].name)
	assert.JSONEq(t, `{"name":"b","ids":["1"]}`, string(clients[0].data))

	clients, err = decodeClients(json.RawMessage(`null`))
	require.NoError(t, err)
	assert.Empty(t, clients)

	testCases := []struct {
		name       string
		in         string
		wantErrMsg string
	}{{
		name:       "not_array",
		in:         `{"name":"a"}`,
		wantErrMsg: "cannot unmarshal object",
	}, {
		name:       "no_name",
		in:         `[{"name":"a"},{"ids":["1"]}]`,
		wantErrMsg: "client at index 1: no name",
	}, {
		name:       "not_object",
		in:         `[1]`,
		wantErrMsg: "client at index 0",
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, decErr := decodeClients(json.RawMessage(tc.in))
			assert.ErrorContains(t, decErr, tc.wantErrMsg)
		})
	}
}

func TestSections_read(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(100)
	api.change(func() {
		api.lists = append(
			api.lists,
			api.newList("Zebra", "https://z.example/list.txt"),
			api.newList("Alpha", "http://a.example/list.txt"),
			api.newList("File", "/opt/lists/file.txt"),
		)
		api.rewrites = []rewrite{
			{Domain: "b.example", Answer: "192.0.2.2", Enabled: true},
			{Domain: "a.example", Answer: "192.0.2.9", Enabled: false},
			{Domain: "a.example", Answer: "192.0.2.1", Enabled: true},
		}
		api.clients = []map[string]any{
			{"name": "b", "ids": []any{"192.0.2.2"}},
			{"name": "a", "ids": []any{"192.0.2.1"}},
		}
	})

	// The lists are sorted by URL and have no data of this server.
	assert.JSONEq(t, `{
		"enabled": true,
		"interval": 24,
		"filters": [
			{"url": "http://a.example/list.txt", "name": "Alpha", "enabled": true},
			{"url": "https://lists.example/default.txt", "name": "Default list", "enabled": true},
			{"url": "https://z.example/list.txt", "name": "Zebra", "enabled": true}
		],
		"whitelist_filters": []
	}`, readSection(t, api, "filter_lists"))

	assert.JSONEq(t, `{
		"enabled": true,
		"entries": [
			{"domain": "a.example", "answer": "192.0.2.1", "enabled": true},
			{"domain": "a.example", "answer": "192.0.2.9", "enabled": false},
			{"domain": "b.example", "answer": "192.0.2.2", "enabled": true}
		]
	}`, readSection(t, api, "rewrites"))

	assert.JSONEq(t, `[
		{"name": "a", "ids": ["192.0.2.1"]},
		{"name": "b", "ids": ["192.0.2.2"]}
	]`, readSection(t, api, "clients"))
}
