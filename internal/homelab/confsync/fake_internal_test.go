package confsync

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/AdguardTeam/golibs/logutil/slogutil"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/require"
)

// Common values for tests.
const (
	testTimeout = 5 * time.Second
	testVersion = "v1.0.3-home.3"
	testToken   = "0123456789abcdef0123456789abcdef"
)

// testLogger is the common logger for tests.
var testLogger = slogutil.NewDiscardLogger()

// testStart is a fixed time for tests.
var testStart = time.Unix(1_700_000_000, 0)

// fakeAPI is an in-memory copy of the part of the HTTP API of the server that
// the sections use.  It is safe for concurrent use.
type fakeAPI struct {
	mu *sync.Mutex

	// state maps the name of a section to its settings.
	state map[string]json.RawMessage

	// refuse has the names of the sections whose write call is refused.
	refuse map[string]bool

	// ignore has the names of the sections whose write call returns success
	// but changes nothing.
	ignore map[string]bool

	// writes are the paths of the write calls, in order.
	writes []string

	// notReady is true while the first-run setup is not done.
	notReady bool
}

// defaultState returns the settings of a server after its first-run setup.
func defaultState() (state map[string]json.RawMessage) {
	return map[string]json.RawMessage{
		"user_rules":       json.RawMessage(`[]`),
		"blocked_services": json.RawMessage(`{"schedule":{"time_zone":"UTC"},"ids":[]}`),
		"safe_search":      json.RawMessage(`{"enabled":false,"google":true,"youtube":true}`),
		"safe_browsing":    json.RawMessage(`{"enabled":false}`),
		"parental":         json.RawMessage(`{"enabled":false}`),
		"access": json.RawMessage(
			`{"allowed_clients":[],"disallowed_clients":[],"blocked_hosts":["version.bind"]}`,
		),
	}
}

// newFakeAPI returns a fake API with the default settings.
func newFakeAPI() (api *fakeAPI) {
	return &fakeAPI{
		mu:     &sync.Mutex{},
		state:  defaultState(),
		refuse: map[string]bool{},
		ignore: map[string]bool{},
	}
}

// set changes the settings of a section, as a user does in the admin page.
func (api *fakeAPI) set(name, state string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	api.state[name] = json.RawMessage(state)
}

// get returns the settings of a section.
func (api *fakeAPI) get(name string) (state string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return string(api.state[name])
}

// writeCount returns the number of write calls.
func (api *fakeAPI) writeCount() (n int) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return len(api.writes)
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

	if r.Method == http.MethodGet && r.URL.Path == "/control/status" {
		_, _ = io.WriteString(w, `{"running":true}`)

		return
	}

	for _, s := range allSections() {
		ss := s.(*simpleSection)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == ss.readPath:
			api.serveRead(w, ss)

			return
		case r.Method == ss.writeMethod && r.URL.Path == ss.writePath:
			api.serveWrite(w, r, ss)

			return
		}
	}

	http.NotFound(w, r)
}

// serveRead writes the settings of the section ss.  api.mu must be locked.
func (api *fakeAPI) serveRead(w http.ResponseWriter, ss *simpleSection) {
	state := api.state[ss.sectionName]
	if ss.readField == "" {
		_, _ = w.Write(state)

		return
	}

	_ = json.NewEncoder(w).Encode(map[string]any{
		"enabled":    true,
		ss.readField: state,
	})
}

// serveWrite stores the settings of the section ss.  api.mu must be locked.
func (api *fakeAPI) serveWrite(w http.ResponseWriter, r *http.Request, ss *simpleSection) {
	api.writes = append(api.writes, r.URL.Path)

	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "bad content type", http.StatusUnsupportedMediaType)

		return
	}

	if api.refuse[ss.sectionName] {
		http.Error(w, "refused by the test", http.StatusBadRequest)

		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	state := json.RawMessage(body)
	if ss.writeField != "" {
		obj := map[string]json.RawMessage{}
		err = json.Unmarshal(body, &obj)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}

		state = obj[ss.writeField]
	}

	if !api.ignore[ss.sectionName] {
		api.state[ss.sectionName] = state
	}
}

// startTestMain starts a main server for api on a free local port and stops it
// when the test ends.
func startTestMain(tb testing.TB, api http.Handler, ver string) (s *MainServer, st *status) {
	tb.Helper()

	conf := &Config{
		Role:    RoleMain,
		Token:   testToken,
		Addr:    "127.0.0.1:0",
		Version: ver,
	}

	st = newStatus(RoleMain)
	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	s, err := StartMain(ctx, testLogger, conf, newLocalAPI(api), st)
	require.NoError(tb, err)

	tb.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()

		require.NoError(tb, s.Shutdown(shutdownCtx))
	})

	return s, st
}

// newTestFollower returns a follower of the main server at mainAddr for api.
func newTestFollower(
	tb testing.TB,
	api http.Handler,
	mainAddr string,
	token string,
	ver string,
) (f *follower, st *status) {
	tb.Helper()

	conf := &Config{
		MainURL:  &url.URL{Scheme: "http", Host: mainAddr},
		Role:     RoleFollower,
		Token:    token,
		Version:  ver,
		Interval: MinInterval,
	}

	st = newStatus(RoleFollower)

	return newFollower(testLogger, conf, newLocalAPI(api), st), st
}

// requireSameState requires that the two servers have the same settings in all
// sections.
func requireSameState(tb testing.TB, mainAPI, followerAPI *fakeAPI) {
	tb.Helper()

	for _, s := range allSections() {
		same, err := sameSettings(
			[]byte(mainAPI.get(s.name())),
			[]byte(followerAPI.get(s.name())),
		)
		require.NoError(tb, err)
		require.True(tb, same, "section %q differs", s.name())
	}
}

// requestCount returns the number of requests with the result res that the
// main server has counted.
func requestCount(st *status, res string) (n uint64) {
	st.mu.Lock()
	defer st.mu.Unlock()

	return st.requests[res]
}

// requestTotal returns the number of all requests that the main server has
// counted.
func requestTotal(st *status) (n uint64) {
	st.mu.Lock()
	defer st.mu.Unlock()

	for _, v := range st.requests {
		n += v
	}

	return n
}
