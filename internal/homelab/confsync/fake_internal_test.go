package confsync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
	"github.com/AdguardTeam/golibs/testutil"
	"github.com/stretchr/testify/require"
)

// Common values for tests.
const (
	testTimeout = 5 * time.Second
	testVersion = "v1.0.3-home.4"
	testToken   = "0123456789abcdef0123456789abcdef"
)

// testLogger is the common logger for tests.
var testLogger = slogutil.NewDiscardLogger()

// testStart is a fixed time for tests.
var testStart = time.Unix(1_700_000_000, 0)

// fakeList is a filter list of the fake API.
type fakeList struct {
	URL         string `json:"url"`
	Name        string `json:"name"`
	LastUpdated string `json:"last_updated,omitempty"`
	ID          int    `json:"id"`
	RulesCount  int    `json:"rules_count"`
	Enabled     bool   `json:"enabled"`
}

// fakeAPI is an in-memory copy of the part of the HTTP API of the server that
// the sections use.  It refuses the calls that the real server refuses.  It is
// safe for concurrent use.
type fakeAPI struct {
	mu *sync.Mutex

	// state maps the name of a simple section to its settings.
	state map[string]json.RawMessage

	// refuse has the names of the simple sections whose write call is refused.
	refuse map[string]bool

	// ignore has the names of the simple sections whose write call returns
	// success but changes nothing.
	ignore map[string]bool

	// unreachable has the URLs of the filter lists that cannot be downloaded.
	unreachable map[string]bool

	// lists and allowlists are the filter lists.
	lists      []fakeList
	allowlists []fakeList

	// rewrites are the DNS rewrites.
	rewrites []rewrite

	// clients are the persistent clients in the form of the API.
	clients []map[string]any

	// dnsInfo is the response of GET /control/dns_info without the state of
	// the protection.
	dnsInfo map[string]json.RawMessage

	// now returns the current time for the pause of the protection.
	now func() (t time.Time)

	// disabledUntil is the end of the pause of the protection, if any.
	disabledUntil *time.Time

	// writes are the paths of the write calls, in order.
	writes []string

	// nextID is the identifier of the next filter list.  It is different on
	// each server.
	nextID int

	// interval is the update interval of the filter lists in hours.
	interval int

	// filteringEnabled and rewritesEnabled are the main switches.
	filteringEnabled bool
	rewritesEnabled  bool

	// protectionEnabled is the main switch of the protection.
	protectionEnabled bool

	// notReady is true while the first-run setup is not done.
	notReady bool
}

// defaultState returns the settings of the simple sections of a server after
// its first-run setup.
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
		"query_log": json.RawMessage(
			`{"ignored":[],"interval":7776000000,"enabled":true,"ignored_enabled":false,` +
				`"anonymize_client_ip":false}`,
		),
		"statistics": json.RawMessage(
			`{"ignored":[],"interval":86400000,"enabled":true,"ignored_enabled":false}`,
		),
	}
}

// Members of the DNS settings that are not synchronized.  A server refuses to
// get them in a call from the synchronization, see [fakeAPI.serveDNSConfig].
const (
	testUpstreamFile     = "/opt/own/upstreams.txt"
	testDefaultLocalPTRs = `["192.0.2.53"]`
)

// defaultDNSInfo returns the DNS settings of a server after its first-run
// setup, in the form of GET /control/dns_info.
func defaultDNSInfo() (info map[string]json.RawMessage) {
	return map[string]json.RawMessage{
		"upstream_dns":                json.RawMessage(`["https://dns10.quad9.net/dns-query"]`),
		"upstream_dns_file":           json.RawMessage(`""`),
		"bootstrap_dns":               json.RawMessage(`["9.9.9.10","149.112.112.10"]`),
		"fallback_dns":                json.RawMessage(`[]`),
		"ratelimit":                   json.RawMessage(`20`),
		"ratelimit_whitelist":         json.RawMessage(`[]`),
		"blocking_mode":               json.RawMessage(`"default"`),
		"blocking_ipv4":               json.RawMessage(`""`),
		"blocking_ipv6":               json.RawMessage(`""`),
		"upstream_mode":               json.RawMessage(`"load_balance"`),
		"edns_cs_enabled":             json.RawMessage(`false`),
		"edns_cs_use_custom":          json.RawMessage(`false`),
		"edns_cs_custom_ip":           json.RawMessage(`""`),
		"cache_size":                  json.RawMessage(`4194304`),
		"cache_enabled":               json.RawMessage(`true`),
		"dnssec_enabled":              json.RawMessage(`false`),
		"local_ptr_upstreams":         json.RawMessage(`[]`),
		"default_local_ptr_upstreams": json.RawMessage(testDefaultLocalPTRs),
	}
}

// Common URL of the list that every server has after its first-run setup.
const defaultListURL = "https://lists.example/default.txt"

// newFakeAPI returns a fake API with the default settings.  firstID is the
// identifier of its first filter list.
func newFakeAPI(firstID int) (api *fakeAPI) {
	api = &fakeAPI{
		mu:                &sync.Mutex{},
		state:             defaultState(),
		refuse:            map[string]bool{},
		ignore:            map[string]bool{},
		unreachable:       map[string]bool{},
		dnsInfo:           defaultDNSInfo(),
		now:               time.Now,
		nextID:            firstID,
		interval:          24,
		filteringEnabled:  true,
		rewritesEnabled:   true,
		protectionEnabled: true,
	}

	api.lists = append(api.lists, api.newList("Default list", defaultListURL))

	return api
}

// newList returns a new enabled list.  api.mu must be locked or api must not
// be shared yet.
func (api *fakeAPI) newList(name, listURL string) (l fakeList) {
	api.nextID++

	return fakeList{
		URL:         listURL,
		Name:        name,
		LastUpdated: fmt.Sprintf("2026-12-26T00:00:%02dZ", api.nextID%60),
		ID:          api.nextID,
		RulesCount:  1000 + api.nextID,
		Enabled:     true,
	}
}

// set changes the settings of a simple section, as a user does in the admin
// page.
func (api *fakeAPI) set(name, state string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	api.state[name] = json.RawMessage(state)
}

// get returns the settings of a simple section.
func (api *fakeAPI) get(name string) (state string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return string(api.state[name])
}

// change calls f with the lock held, to change the other settings as a user
// does in the admin page.
func (api *fakeAPI) change(f func()) {
	api.mu.Lock()
	defer api.mu.Unlock()

	f()
}

// writeCount returns the number of write calls.
func (api *fakeAPI) writeCount() (n int) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return len(api.writes)
}

// writePaths returns the paths of the write calls since the call number from.
func (api *fakeAPI) writePaths(from int) (paths []string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return slices.Clone(api.writes[from:])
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

	if r.Method != http.MethodGet {
		api.writes = append(api.writes, r.URL.Path)

		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad content type", http.StatusUnsupportedMediaType)

			return
		}
	}

	if h, ok := api.routes()[r.Method+" "+r.URL.Path]; ok {
		h(w, r)

		return
	}

	if !api.serveSimple(w, r) {
		http.NotFound(w, r)
	}
}

// routes returns the handlers of the calls that are not for a simple section.
// api.mu must be locked.
func (api *fakeAPI) routes() (routes map[string]http.HandlerFunc) {
	return map[string]http.HandlerFunc{
		"GET /control/status":                  api.serveStatus,
		"GET /control/filtering/status":        api.serveFilteringStatus,
		"POST /control/filtering/config":       api.serveFilteringConfig,
		"POST /control/filtering/add_url":      api.serveAddURL,
		"POST /control/filtering/remove_url":   api.serveRemoveURL,
		"POST /control/filtering/set_url":      api.serveSetURL,
		"GET /control/rewrite/list":            api.serveRewriteList,
		"GET /control/rewrite/settings":        api.serveRewriteSettings,
		"PUT /control/rewrite/settings/update": api.serveRewriteSettingsUpdate,
		"POST /control/rewrite/add":            api.serveRewriteAdd,
		"POST /control/rewrite/delete":         api.serveRewriteDelete,
		"GET /control/clients":                 api.serveClients,
		"POST /control/clients/add":            api.serveClientAdd,
		"POST /control/clients/delete":         api.serveClientDelete,
		"GET /control/dns_info":                api.serveDNSInfo,
		"POST /control/dns_config":             api.serveDNSConfig,
		"POST /control/protection":             api.serveProtection,
	}
}

// writeJSON writes v as the response.
func writeJSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

// readJSON decodes the body of r into v.  It writes the error to w and returns
// false if the body is bad.
func readJSON(w http.ResponseWriter, r *http.Request, v any) (ok bool) {
	err := json.NewDecoder(r.Body).Decode(v)
	if err != nil {
		http.Error(w, "decoding request: "+err.Error(), http.StatusBadRequest)

		return false
	}

	return true
}

// serveStatus is the handler for GET /control/status.
func (api *fakeAPI) serveStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"running": true})
}

// serveFilteringStatus is the handler for GET /control/filtering/status.
func (api *fakeAPI) serveFilteringStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"enabled":           api.filteringEnabled,
		"interval":          api.interval,
		"filters":           api.lists,
		"whitelist_filters": api.allowlists,
		"user_rules":        api.state["user_rules"],
	})
}

// serveFilteringConfig is the handler for POST /control/filtering/config.
func (api *fakeAPI) serveFilteringConfig(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Interval int  `json:"interval"`
		Enabled  bool `json:"enabled"`
	}{}
	if !readJSON(w, r, &req) {
		return
	}

	api.filteringEnabled, api.interval = req.Enabled, req.Interval
}

// listsOf returns the lists of one kind.
func (api *fakeAPI) listsOf(whitelist bool) (lists *[]fakeList) {
	if whitelist {
		return &api.allowlists
	}

	return &api.lists
}

// serveAddURL is the handler for POST /control/filtering/add_url.
func (api *fakeAPI) serveAddURL(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Name      string `json:"name"`
		URL       string `json:"url"`
		Whitelist bool   `json:"whitelist"`
	}{}
	if !readJSON(w, r, &req) {
		return
	}

	lists := api.listsOf(req.Whitelist)
	switch {
	case slices.ContainsFunc(*lists, func(l fakeList) (ok bool) { return l.URL == req.URL }):
		http.Error(w, "filter with this url already exists", http.StatusBadRequest)
	case api.unreachable[req.URL]:
		http.Error(w, "couldn't fetch filter from url", http.StatusBadRequest)
	default:
		*lists = append(*lists, api.newList(req.Name, req.URL))
	}
}

// serveRemoveURL is the handler for POST /control/filtering/remove_url.
func (api *fakeAPI) serveRemoveURL(w http.ResponseWriter, r *http.Request) {
	req := struct {
		URL       string `json:"url"`
		Whitelist bool   `json:"whitelist"`
	}{}
	if !readJSON(w, r, &req) {
		return
	}

	lists := api.listsOf(req.Whitelist)
	i := slices.IndexFunc(*lists, func(l fakeList) (ok bool) { return l.URL == req.URL })
	if i < 0 {
		http.Error(w, "no filter with this url", http.StatusBadRequest)

		return
	}

	*lists = slices.Delete(*lists, i, i+1)
}

// serveSetURL is the handler for POST /control/filtering/set_url.
func (api *fakeAPI) serveSetURL(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Data *struct {
			Name    string `json:"name"`
			URL     string `json:"url"`
			Enabled bool   `json:"enabled"`
		} `json:"data"`
		URL       string `json:"url"`
		Whitelist bool   `json:"whitelist"`
	}{}
	if !readJSON(w, r, &req) {
		return
	}

	lists := api.listsOf(req.Whitelist)
	i := slices.IndexFunc(*lists, func(l fakeList) (ok bool) { return l.URL == req.URL })
	if i < 0 || req.Data == nil || req.Data.URL != req.URL {
		http.Error(w, "bad set_url request", http.StatusBadRequest)

		return
	}

	(*lists)[i].Name, (*lists)[i].Enabled = req.Data.Name, req.Data.Enabled
}

// serveRewriteList is the handler for GET /control/rewrite/list.
func (api *fakeAPI) serveRewriteList(w http.ResponseWriter, _ *http.Request) {
	// The real server sends an empty array, never null.
	writeJSON(w, append([]rewrite{}, api.rewrites...))
}

// serveRewriteSettings is the handler for GET /control/rewrite/settings.
func (api *fakeAPI) serveRewriteSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, rewriteSettings{Enabled: api.rewritesEnabled})
}

// serveRewriteSettingsUpdate is the handler for PUT
// /control/rewrite/settings/update.
func (api *fakeAPI) serveRewriteSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	req := rewriteSettings{}
	if readJSON(w, r, &req) {
		api.rewritesEnabled = req.Enabled
	}
}

// serveRewriteAdd is the handler for POST /control/rewrite/add.
func (api *fakeAPI) serveRewriteAdd(w http.ResponseWriter, r *http.Request) {
	req := rewrite{}
	if !readJSON(w, r, &req) {
		return
	}

	if req.Domain == "" || req.Answer == "" {
		http.Error(w, "normalizing: empty", http.StatusBadRequest)

		return
	}

	api.rewrites = append(api.rewrites, req)
}

// serveRewriteDelete is the handler for POST /control/rewrite/delete.
func (api *fakeAPI) serveRewriteDelete(w http.ResponseWriter, r *http.Request) {
	req := rewrite{}
	if !readJSON(w, r, &req) {
		return
	}

	api.rewrites = slices.DeleteFunc(api.rewrites, func(rw rewrite) (ok bool) {
		return rw.key() == req.key()
	})
}

// serveClients is the handler for GET /control/clients.
func (api *fakeAPI) serveClients(w http.ResponseWriter, _ *http.Request) {
	clients := make([]map[string]any, 0, len(api.clients))
	for _, c := range api.clients {
		out := map[string]any{"whois_info": map[string]any{"orgname": fmt.Sprint(api.nextID)}}
		for k, v := range c {
			out[k] = v
		}

		clients = append(clients, out)
	}

	writeJSON(w, map[string]any{
		"clients":        clients,
		"auto_clients":   []map[string]any{{"ip": "192.0.2.9", "name": "seen-on-this-server"}},
		"supported_tags": []string{"device_tv"},
	})
}

// clientIDs returns the identifiers of the client c.
func clientIDs(c map[string]any) (ids []string) {
	raw, _ := c["ids"].([]any)
	for _, id := range raw {
		ids = append(ids, fmt.Sprint(id))
	}

	return ids
}

// serveClientAdd is the handler for POST /control/clients/add.
func (api *fakeAPI) serveClientAdd(w http.ResponseWriter, r *http.Request) {
	c := map[string]any{}
	if !readJSON(w, r, &c) {
		return
	}

	name, _ := c["name"].(string)
	ids := clientIDs(c)
	if name == "" || len(ids) == 0 {
		http.Error(w, "client must have a name and an id", http.StatusBadRequest)

		return
	}

	for _, other := range api.clients {
		if other["name"] == name {
			http.Error(w, "client already exists", http.StatusBadRequest)

			return
		}

		for _, id := range clientIDs(other) {
			if slices.Contains(ids, id) {
				http.Error(w, "another client uses the same id", http.StatusBadRequest)

				return
			}
		}
	}

	api.clients = append(api.clients, c)
}

// serveClientDelete is the handler for POST /control/clients/delete.
func (api *fakeAPI) serveClientDelete(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Name string `json:"name"`
	}{}
	if !readJSON(w, r, &req) {
		return
	}

	i := slices.IndexFunc(api.clients, func(c map[string]any) (ok bool) {
		return c["name"] == req.Name
	})
	if i < 0 {
		http.Error(w, "client not found", http.StatusBadRequest)

		return
	}

	api.clients = slices.Delete(api.clients, i, i+1)
}

// serveDNSInfo is the handler for GET /control/dns_info.  Like the real
// server, it sets the protection to on when the pause is over.
func (api *fakeAPI) serveDNSInfo(w http.ResponseWriter, _ *http.Request) {
	if api.disabledUntil != nil && !api.now().Before(*api.disabledUntil) {
		api.protectionEnabled, api.disabledUntil = true, nil
	}

	info := map[string]any{
		"protection_enabled":        api.protectionEnabled,
		"protection_disabled_until": api.disabledUntil,
	}
	for name, value := range api.dnsInfo {
		info[name] = value
	}

	writeJSON(w, info)
}

// serveDNSConfig is the handler for POST /control/dns_config.  Like the real
// server, it changes only the members that the request has.  Unlike the real
// server, it refuses the members that the synchronization must never send.
func (api *fakeAPI) serveDNSConfig(w http.ResponseWriter, r *http.Request) {
	req := map[string]json.RawMessage{}
	if !readJSON(w, r, &req) {
		return
	}

	for name := range req {
		if !keepDNSMember(name) {
			http.Error(w, "member must not be sent: "+name, http.StatusBadRequest)

			return
		}
	}

	if api.refuse["dns_settings"] {
		http.Error(w, "refused by the test", http.StatusBadRequest)

		return
	}

	if api.ignore["dns_settings"] {
		return
	}

	// Like the real server, keep the old addresses if their mode is not on in
	// the request.
	if !isJSONValue(req["blocking_mode"], `"custom_ip"`) {
		delete(req, "blocking_ipv4")
		delete(req, "blocking_ipv6")
	}

	if !isJSONValue(req["edns_cs_use_custom"], `true`) {
		delete(req, "edns_cs_custom_ip")
	}

	maps.Copy(api.dnsInfo, req)
}

// serveProtection is the handler for POST /control/protection.
func (api *fakeAPI) serveProtection(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Enabled  bool `json:"enabled"`
		Duration uint `json:"duration"`
	}{}
	if !readJSON(w, r, &req) {
		return
	}

	switch {
	case api.refuse["protection"]:
		http.Error(w, "refused by the test", http.StatusBadRequest)
	case req.Enabled && req.Duration > 0:
		const msg = "Setting a duration is only allowed with protection disabling"
		http.Error(w, msg, http.StatusBadRequest)
	case req.Duration > 0:
		until := api.now().Add(time.Duration(req.Duration) * time.Millisecond)
		api.protectionEnabled, api.disabledUntil = false, &until
	default:
		api.protectionEnabled, api.disabledUntil = req.Enabled, nil
	}
}

// setProtection sets the state of the protection as a user does on the
// dashboard.  A pause of zero means no end.
func (api *fakeAPI) setProtection(enabled bool, pause time.Duration) {
	api.change(func() {
		api.protectionEnabled, api.disabledUntil = enabled, nil
		if pause > 0 {
			until := api.now().Add(pause)
			api.disabledUntil = &until
		}
	})
}

// setDNS sets one member of the DNS settings as a user does on the dashboard.
func (api *fakeAPI) setDNS(name, value string) {
	api.change(func() {
		api.dnsInfo[name] = json.RawMessage(value)
	})
}

// getDNS returns one member of the DNS settings.
func (api *fakeAPI) getDNS(name string) (value string) {
	api.mu.Lock()
	defer api.mu.Unlock()

	return string(api.dnsInfo[name])
}

// serveSimple serves the call if it is for a simple section.  api.mu must be
// locked.
func (api *fakeAPI) serveSimple(w http.ResponseWriter, r *http.Request) (ok bool) {
	for _, s := range allSections() {
		ss, isSimple := s.(*simpleSection)
		if !isSimple {
			continue
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == ss.readPath:
			_, _ = w.Write(api.state[ss.sectionName])

			return true
		case r.Method == ss.writeMethod && r.URL.Path == ss.writePath:
			api.serveSimpleWrite(w, r, ss)

			return true
		}
	}

	return false
}

// serveSimpleWrite stores the settings of the simple section ss.  api.mu must
// be locked.
func (api *fakeAPI) serveSimpleWrite(w http.ResponseWriter, r *http.Request, ss *simpleSection) {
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
	s, err := StartMain(ctx, testLogger, conf, localapi.New(api), st)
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

	return newFollower(testLogger, conf, localapi.New(api), st), st
}

// newTestPair returns a main server and a follower with their fake APIs.  The
// two servers have the same settings.
func newTestPair(tb testing.TB) (mainAPI, followerAPI *fakeAPI, f *follower, st *status) {
	tb.Helper()

	// The identifiers of the lists are different on each server.
	mainAPI, followerAPI = newFakeAPI(100), newFakeAPI(200)
	srv, _ := startTestMain(tb, mainAPI, testVersion)
	f, st = newTestFollower(tb, followerAPI, srv.Addr().String(), testToken, testVersion)

	return mainAPI, followerAPI, f, st
}

// readSection returns the settings of the section with the name name on the
// server with api, in the form that the section reads.
func readSection(tb testing.TB, api *fakeAPI, name string) (state string) {
	tb.Helper()

	ctx := testutil.ContextWithTimeout(tb, testTimeout)
	for _, s := range allSections() {
		if s.name() != name {
			continue
		}

		data, err := s.read(ctx, localapi.New(api))
		require.NoError(tb, err)

		return string(data)
	}

	require.Failf(tb, "no section", "name %q", name)

	return ""
}

// requireSameState requires that the two servers have the same settings in all
// sections.
func requireSameState(tb testing.TB, mainAPI, followerAPI *fakeAPI) {
	tb.Helper()

	for _, s := range allSections() {
		same, err := sectionSame(
			s,
			[]byte(readSection(tb, mainAPI, s.name())),
			[]byte(readSection(tb, followerAPI, s.name())),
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
