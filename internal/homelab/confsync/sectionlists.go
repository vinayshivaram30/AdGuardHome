package confsync

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/errors"
)

// filterList is one blocklist or allowlist.  It has only the members that are
// the same on all servers: not the identifier, the time of the last update,
// and the number of rules.
type filterList struct {
	URL     string `json:"url"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// filterListsState is the state of the section with the filter lists.
type filterListsState struct {
	Filters          []filterList `json:"filters"`
	WhitelistFilters []filterList `json:"whitelist_filters"`
	Interval         uint32       `json:"interval"`
	Enabled          bool         `json:"enabled"`
}

// filterListsSection is the section with the blocklists, the allowlists, and
// the settings of the filtering.  A list is identified by its URL.
//
// A list whose address is a path of a file is not synchronized: the file only
// exists on one machine.  Such a list is left as it is on each server.
type filterListsSection struct{}

// type check
var _ section = filterListsSection{}

// name implements the [section] interface for filterListsSection.
func (filterListsSection) name() (n string) {
	return "filter_lists"
}

// read implements the [section] interface for filterListsSection.
func (filterListsSection) read(
	ctx context.Context,
	api *localapi.API,
) (state json.RawMessage, err error) {
	st, err := getJSON[filterListsState](ctx, api, "/control/filtering/status")
	if err != nil {
		return nil, err
	}

	st.Filters = remoteLists(st.Filters)
	st.WhitelistFilters = remoteLists(st.WhitelistFilters)

	return json.Marshal(st)
}

// remoteLists returns the lists whose address is an HTTP or HTTPS URL, sorted
// by URL.
func remoteLists(lists []filterList) (remote []filterList) {
	remote = make([]filterList, 0, len(lists))
	for _, l := range lists {
		if strings.HasPrefix(l.URL, "http://") || strings.HasPrefix(l.URL, "https://") {
			remote = append(remote, l)
		}
	}

	slices.SortFunc(remote, func(a, b filterList) (res int) {
		return cmp.Compare(a.URL, b.URL)
	})

	return remote
}

// apply implements the [section] interface for filterListsSection.
func (filterListsSection) apply(
	ctx context.Context,
	api *localapi.API,
	wantData json.RawMessage,
	haveData json.RawMessage,
) (err error) {
	want, have := filterListsState{}, filterListsState{}
	err = errors.Join(json.Unmarshal(wantData, &want), json.Unmarshal(haveData, &have))
	if err != nil {
		return fmt.Errorf("decoding: %w", err)
	}

	var errs []error
	if want.Enabled != have.Enabled || want.Interval != have.Interval {
		_, err = api.Do(ctx, http.MethodPost, "/control/filtering/config", map[string]any{
			"enabled":  want.Enabled,
			"interval": want.Interval,
		})
		errs = append(errs, err)
	}

	errs = append(errs, applyLists(ctx, api, want.Filters, have.Filters, false)...)
	errs = append(errs, applyLists(ctx, api, want.WhitelistFilters, have.WhitelistFilters, true)...)

	return errors.Join(errs...)
}

// applyLists changes the lists of one kind on this server from have to want.
// It goes on after an error, so that one list that cannot be downloaded does
// not stop the other lists.
func applyLists(
	ctx context.Context,
	api *localapi.API,
	want []filterList,
	have []filterList,
	whitelist bool,
) (errs []error) {
	wantByURL := indexBy(want, func(l filterList) (k string) { return l.URL })
	haveByURL := indexBy(have, func(l filterList) (k string) { return l.URL })

	for _, h := range have {
		if _, ok := wantByURL[h.URL]; !ok {
			_, err := api.Do(ctx, http.MethodPost, "/control/filtering/remove_url", map[string]any{
				"url":       h.URL,
				"whitelist": whitelist,
			})
			errs = append(errs, err)
		}
	}

	for _, w := range want {
		h, ok := haveByURL[w.URL]
		switch {
		case !ok:
			errs = append(errs, addList(ctx, api, w, whitelist))
		case h != w:
			errs = append(errs, setList(ctx, api, w, whitelist))
		}
	}

	return errs
}

// addList adds the list l to this server.  The server downloads the list
// during the call.
func addList(ctx context.Context, api *localapi.API, l filterList, whitelist bool) (err error) {
	_, err = api.Do(ctx, http.MethodPost, "/control/filtering/add_url", map[string]any{
		"name":      l.Name,
		"url":       l.URL,
		"whitelist": whitelist,
	})
	if err != nil || l.Enabled {
		return err
	}

	// A new list is always enabled.
	return setList(ctx, api, l, whitelist)
}

// setList sets the name and the state of the list with the URL of l.
func setList(ctx context.Context, api *localapi.API, l filterList, whitelist bool) (err error) {
	_, err = api.Do(ctx, http.MethodPost, "/control/filtering/set_url", map[string]any{
		"url":       l.URL,
		"whitelist": whitelist,
		"data":      l,
	})

	return err
}

// rewrite is one DNS rewrite.  It is identified by its domain and its answer.
type rewrite struct {
	Domain  string `json:"domain"`
	Answer  string `json:"answer"`
	Enabled bool   `json:"enabled"`
}

// key returns the identity of the rewrite.
func (rw rewrite) key() (k string) {
	return rw.Domain + "\x00" + rw.Answer
}

// rewritesState is the state of the section with the DNS rewrites.
type rewritesState struct {
	Entries []rewrite `json:"entries"`
	Enabled bool      `json:"enabled"`
}

// rewriteSettings is the form of the settings of the rewrites in the API.
type rewriteSettings struct {
	Enabled bool `json:"enabled"`
}

// rewritesSection is the section with the DNS rewrites.
type rewritesSection struct{}

// type check
var _ section = rewritesSection{}

// name implements the [section] interface for rewritesSection.
func (rewritesSection) name() (n string) {
	return "rewrites"
}

// read implements the [section] interface for rewritesSection.
func (rewritesSection) read(
	ctx context.Context,
	api *localapi.API,
) (state json.RawMessage, err error) {
	settings, err := getJSON[rewriteSettings](ctx, api, "/control/rewrite/settings")
	if err != nil {
		return nil, err
	}

	entries, err := getJSON[[]rewrite](ctx, api, "/control/rewrite/list")
	if err != nil {
		return nil, err
	}

	slices.SortFunc(entries, func(a, b rewrite) (res int) {
		return cmp.Compare(a.key(), b.key())
	})

	return json.Marshal(rewritesState{
		Entries: entries,
		Enabled: settings.Enabled,
	})
}

// apply implements the [section] interface for rewritesSection.
func (rewritesSection) apply(
	ctx context.Context,
	api *localapi.API,
	wantData json.RawMessage,
	haveData json.RawMessage,
) (err error) {
	want, have := rewritesState{}, rewritesState{}
	err = errors.Join(json.Unmarshal(wantData, &want), json.Unmarshal(haveData, &have))
	if err != nil {
		return fmt.Errorf("decoding: %w", err)
	}

	var errs []error
	if want.Enabled != have.Enabled {
		_, err = api.Do(
			ctx,
			http.MethodPut,
			"/control/rewrite/settings/update",
			rewriteSettings{Enabled: want.Enabled},
		)
		errs = append(errs, err)
	}

	wantByKey := indexBy(want.Entries, rewrite.key)
	haveByKey := indexBy(have.Entries, rewrite.key)

	// Remove before adding.  A rewrite that only changes its state is removed
	// and added again.
	for _, h := range have.Entries {
		if w, ok := wantByKey[h.key()]; !ok || w != h {
			_, err = api.Do(ctx, http.MethodPost, "/control/rewrite/delete", h)
			errs = append(errs, err)
		}
	}

	for _, w := range want.Entries {
		if h, ok := haveByKey[w.key()]; !ok || h != w {
			_, err = api.Do(ctx, http.MethodPost, "/control/rewrite/add", w)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// clientOutputOnly are the members of a client in the API that the server only
// sends and that can be different on each server.
var clientOutputOnly = []string{"disallowed", "disallowed_rule", "whois_info"}

// clientsSection is the section with the persistent clients, which hold the
// settings of single devices.  A client is identified by its name.
type clientsSection struct{}

// type check
var _ section = clientsSection{}

// name implements the [section] interface for clientsSection.
func (clientsSection) name() (n string) {
	return "clients"
}

// read implements the [section] interface for clientsSection.
func (clientsSection) read(
	ctx context.Context,
	api *localapi.API,
) (state json.RawMessage, err error) {
	type clientsResp struct {
		Clients []map[string]json.RawMessage `json:"clients"`
	}

	resp, err := getJSON[clientsResp](ctx, api, "/control/clients")
	if err != nil {
		return nil, err
	}

	clients := make([]map[string]json.RawMessage, 0, len(resp.Clients))
	for _, c := range resp.Clients {
		for _, member := range clientOutputOnly {
			delete(c, member)
		}

		clients = append(clients, c)
	}

	slices.SortFunc(clients, func(a, b map[string]json.RawMessage) (res int) {
		return cmp.Compare(string(a["name"]), string(b["name"]))
	})

	return json.Marshal(clients)
}

// apply implements the [section] interface for clientsSection.
//
// A client that has changed is removed and added again, and all removals come
// before all additions.  So two clients can exchange an identifier, which the
// server refuses when it is done with two updates.
func (clientsSection) apply(
	ctx context.Context,
	api *localapi.API,
	wantData json.RawMessage,
	haveData json.RawMessage,
) (err error) {
	want, err := decodeClients(wantData)
	if err != nil {
		return fmt.Errorf("decoding wanted clients: %w", err)
	}

	have, err := decodeClients(haveData)
	if err != nil {
		return fmt.Errorf("decoding present clients: %w", err)
	}

	haveByName := indexBy(have, namedClient.clientName)
	wantByName := indexBy(want, namedClient.clientName)

	var errs []error
	for _, h := range have {
		if w, ok := wantByName[h.name]; !ok || !w.same(h) {
			_, err = api.Do(ctx, http.MethodPost, "/control/clients/delete", map[string]string{
				"name": h.name,
			})
			errs = append(errs, err)
		}
	}

	for _, w := range want {
		if h, ok := haveByName[w.name]; !ok || !w.same(h) {
			_, err = api.Do(ctx, http.MethodPost, "/control/clients/add", w.data)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// namedClient is a client in the form of the API with its name.
type namedClient struct {
	name string
	data json.RawMessage
}

// clientName returns the name of the client.
func (c namedClient) clientName() (n string) {
	return c.name
}

// same returns true if c and other have the same settings.
func (c namedClient) same(other namedClient) (ok bool) {
	ok, err := sameSettings(c.data, other.data)

	return err == nil && ok
}

// decodeClients decodes the state of the section with the clients.
func decodeClients(data json.RawMessage) (clients []namedClient, err error) {
	var raw []json.RawMessage
	err = json.Unmarshal(data, &raw)
	if err != nil {
		return nil, err
	}

	clients = make([]namedClient, 0, len(raw))
	for i, item := range raw {
		named := struct {
			Name string `json:"name"`
		}{}

		err = json.Unmarshal(item, &named)
		if err != nil {
			return nil, fmt.Errorf("client at index %d: %w", i, err)
		}

		if named.Name == "" {
			return nil, fmt.Errorf("client at index %d: no name", i)
		}

		clients = append(clients, namedClient{name: named.Name, data: item})
	}

	return clients, nil
}

// getJSON calls the GET method of the API at path and decodes the response.
func getJSON[T any](ctx context.Context, api *localapi.API, path string) (v T, err error) {
	resp, err := api.Do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return v, err
	}

	err = json.Unmarshal(resp, &v)
	if err != nil {
		return v, fmt.Errorf("GET %s: decoding response: %w", path, err)
	}

	return v, nil
}

// indexBy returns a map from the key of each item to the item.
func indexBy[T any](items []T, key func(item T) (k string)) (m map[string]T) {
	m = make(map[string]T, len(items))
	for _, item := range items {
		m[key(item)] = item
	}

	return m
}
