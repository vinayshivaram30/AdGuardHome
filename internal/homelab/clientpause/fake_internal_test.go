package clientpause

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
	"github.com/stretchr/testify/require"
)

// Common values for tests.
const (
	testTimeout = 5 * time.Second
	testToken   = "0123456789abcdef0123456789abcdef"
)

// testLogger is the common logger for tests.
var testLogger = slogutil.NewDiscardLogger()

// testStart is a fixed time for tests.
var testStart = time.Unix(1_700_000_000, 0).UTC()

// Settings of the client of the tests before a pause, in the form of the API.
const testTV = `{
	"name": "TV",
	"ids": ["192.0.2.6"],
	"use_global_settings": false,
	"filtering_enabled": true,
	"parental_enabled": true,
	"safebrowsing_enabled": true,
	"safe_search": {"enabled": true, "youtube": true},
	"use_global_blocked_services": false,
	"blocked_services": ["tiktok"],
	"blocked_services_schedule": {"time_zone": "Asia/Kolkata"},
	"tags": ["device_tv"],
	"upstreams": []
}`

// fakeAPI is a fake of the part of the HTTP API of the server that the package
// uses.  It refuses what the real server refuses.  It is safe for concurrent
// use.
type fakeAPI struct {
	mu *sync.Mutex

	// clients are the persistent clients in the form of the API.
	clients []map[string]json.RawMessage

	// updates are the names of the clients in the update calls, in order.
	updates []string

	// refuse makes the update call fail.
	refuse bool

	// notReady is true while the first-run setup is not done.
	notReady bool

	// noClientRoutes is true while the server is in its start and does not
	// have the routes for the clients yet.
	noClientRoutes bool
}

// newFakeAPI returns a fake API with the clients that have the settings.
func newFakeAPI(tb testing.TB, clients ...string) (api *fakeAPI) {
	tb.Helper()

	api = &fakeAPI{mu: &sync.Mutex{}}
	for _, c := range clients {
		members := map[string]json.RawMessage{}
		require.NoError(tb, json.Unmarshal([]byte(c), &members))

		api.clients = append(api.clients, members)
	}

	return api
}

// change calls f while the fake API is locked.
func (api *fakeAPI) change(f func()) {
	api.mu.Lock()
	defer api.mu.Unlock()

	f()
}

// index returns the index of the client with the name, or -1.  api.mu must be
// locked.
func (api *fakeAPI) index(name string) (i int) {
	want, _ := json.Marshal(name)

	return slices.IndexFunc(api.clients, func(c map[string]json.RawMessage) (ok bool) {
		return string(c["name"]) == string(want)
	})
}

// client returns the settings of the client with the name as JSON, or an empty
// string.
func (api *fakeAPI) client(tb testing.TB, name string) (settings string) {
	tb.Helper()

	api.mu.Lock()
	defer api.mu.Unlock()

	i := api.index(name)
	if i < 0 {
		return ""
	}

	data, err := json.Marshal(api.clients[i])
	require.NoError(tb, err)

	return string(data)
}

// updateCount returns the number of update calls.
func (api *fakeAPI) updateCount() (n int) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return len(api.updates)
}

// type check
var _ http.Handler = (*fakeAPI)(nil)

// ServeHTTP implements the [http.Handler] interface for *fakeAPI.
func (api *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	api.mu.Lock()
	defer api.mu.Unlock()

	if api.notReady {
		// The real server sends a redirect to the setup page.
		http.Redirect(w, r, "/install.html", http.StatusFound)

		return
	}

	if api.noClientRoutes && r.URL.Path != "/control/status" {
		http.NotFound(w, r)

		return
	}

	switch r.Method + " " + r.URL.Path {
	case http.MethodGet + " /control/status":
		_, _ = w.Write([]byte(`{"running":true}`))
	case http.MethodGet + " " + pathClients:
		// The real server adds members that are not settings.
		list := make([]map[string]json.RawMessage, 0, len(api.clients))
		for _, c := range api.clients {
			item := map[string]json.RawMessage{"whois_info": json.RawMessage(`{}`)}
			for k, v := range c {
				item[k] = v
			}

			list = append(list, item)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"clients": list, "auto_clients": []any{}})
	case http.MethodPost + " " + pathClientUpdate:
		api.serveUpdate(w, r)
	default:
		http.NotFound(w, r)
	}
}

// serveUpdate is the handler for the update call.  api.mu must be locked.
func (api *fakeAPI) serveUpdate(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Data map[string]json.RawMessage `json:"data"`
		Name string                     `json:"name"`
	}{}

	err := json.NewDecoder(r.Body).Decode(&req)
	if err != nil || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "bad request", http.StatusBadRequest)

		return
	}

	api.updates = append(api.updates, req.Name)

	i := api.index(req.Name)
	switch {
	case api.refuse:
		http.Error(w, "refused by the test", http.StatusBadRequest)
	case i < 0:
		http.Error(w, "client not found", http.StatusBadRequest)
	case req.Data["whois_info"] != nil:
		http.Error(w, "whois_info is not a setting", http.StatusBadRequest)
	default:
		api.clients[i] = req.Data
	}
}

// testClock is a clock that the test sets.  It is safe for concurrent use.
type testClock struct {
	mu  *sync.Mutex
	now time.Time
}

// newTestClock returns a clock that shows [testStart].
func newTestClock() (c *testClock) {
	return &testClock{mu: &sync.Mutex{}, now: testStart}
}

// Now returns the time of the clock.
func (c *testClock) Now() (t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

// add moves the clock forward.
func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// newTestManager returns a manager for api with a state file in a new
// directory, and its clock.
func newTestManager(tb testing.TB, api http.Handler) (m *Manager, clock *testClock, path string) {
	tb.Helper()

	clock = newTestClock()
	path = filepath.Join(tb.TempDir(), "pauses.json")

	m, err := NewManager(testLogger, localapi.New(api), path, clock.Now)
	require.NoError(tb, err)

	return m, clock, path
}
