package confsync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
)

// section is one group of settings that is synchronized as a unit.
type section interface {
	// name returns the name of the section in the bundle and in the metrics.
	name() (n string)

	// read returns the settings of the section on this server as JSON.
	read(ctx context.Context, api *localapi.API) (state json.RawMessage, err error)

	// apply changes the settings of the section on this server from have to
	// want.  Both are results of read, want from the main server.
	apply(ctx context.Context, api *localapi.API, want, have json.RawMessage) (err error)
}

// comparer is a section with a rule of its own for when two states are the
// same.  The other sections are compared with [sameSettings].
type comparer interface {
	// same returns true if the states want and have mean the same settings.
	// Both are results of read.
	same(want, have json.RawMessage) (ok bool, err error)
}

// sectionSame returns true if the states want and have of the section s mean
// the same settings.
func sectionSame(s section, want, have json.RawMessage) (ok bool, err error) {
	if c, isComparer := s.(comparer); isComparer {
		return c.same(want, have)
	}

	return sameSettings(want, have)
}

// simpleSection is a section that is read with one call of the API and written
// with one call of the API.
type simpleSection struct {
	// sectionName is the name of the section.
	sectionName string

	// readPath is the path of the GET call that reads the settings.
	readPath string

	// readField, if not empty, is the member of the response that holds the
	// settings.  Otherwise the whole response is the settings.
	readField string

	// writeMethod and writePath are the call that writes the settings.
	writeMethod string
	writePath   string

	// writeField, if not empty, is the member of the request that takes the
	// settings.  Otherwise the settings are the whole request.
	writeField string
}

// type check
var _ section = (*simpleSection)(nil)

// name implements the [section] interface for *simpleSection.
func (s *simpleSection) name() (n string) {
	return s.sectionName
}

// read implements the [section] interface for *simpleSection.
func (s *simpleSection) read(
	ctx context.Context,
	api *localapi.API,
) (state json.RawMessage, err error) {
	resp, err := api.Do(ctx, http.MethodGet, s.readPath, nil)
	if err != nil {
		return nil, err
	}

	if s.readField == "" {
		return resp, nil
	}

	obj := map[string]json.RawMessage{}
	err = json.Unmarshal(resp, &obj)
	if err != nil {
		return nil, fmt.Errorf("GET %s: decoding response: %w", s.readPath, err)
	}

	state, ok := obj[s.readField]
	if !ok {
		// The server leaves the member out when it has no value.
		return json.RawMessage("null"), nil
	}

	return state, nil
}

// apply implements the [section] interface for *simpleSection.
func (s *simpleSection) apply(
	ctx context.Context,
	api *localapi.API,
	want json.RawMessage,
	_ json.RawMessage,
) (err error) {
	var body any = want
	if s.writeField != "" {
		body = map[string]json.RawMessage{s.writeField: want}
	}

	_, err = api.Do(ctx, s.writeMethod, s.writePath, body)

	return err
}

// allSections returns the sections in the order in which a follower applies
// them.  The names are a part of the format of the bundle.
func allSections() (sections []section) {
	return []section{&simpleSection{
		sectionName: "user_rules",
		readPath:    "/control/filtering/status",
		readField:   "user_rules",
		writeMethod: http.MethodPost,
		writePath:   "/control/filtering/set_rules",
		writeField:  "rules",
	}, filterListsSection{}, &simpleSection{
		sectionName: "blocked_services",
		readPath:    "/control/blocked_services/get",
		writeMethod: http.MethodPut,
		writePath:   "/control/blocked_services/update",
	}, &simpleSection{
		sectionName: "safe_search",
		readPath:    "/control/safesearch/status",
		writeMethod: http.MethodPut,
		writePath:   "/control/safesearch/settings",
	}, &simpleSection{
		sectionName: "safe_browsing",
		readPath:    "/control/safebrowsing/status",
		writeMethod: http.MethodPut,
		writePath:   "/control/safebrowsing",
	}, &simpleSection{
		sectionName: "parental",
		readPath:    "/control/parental/status",
		writeMethod: http.MethodPut,
		writePath:   "/control/parental",
	}, rewritesSection{}, &simpleSection{
		sectionName: "access",
		readPath:    "/control/access/list",
		writeMethod: http.MethodPost,
		writePath:   "/control/access/set",
	}, clientsSection{}, dnsSettingsSection{}, protectionSection{
		now: time.Now,
	}, &simpleSection{
		sectionName: "query_log",
		readPath:    "/control/querylog/config",
		writeMethod: http.MethodPut,
		writePath:   "/control/querylog/config/update",
	}, &simpleSection{
		sectionName: "statistics",
		readPath:    "/control/stats/config",
		writeMethod: http.MethodPut,
		writePath:   "/control/stats/config/update",
	}}
}
