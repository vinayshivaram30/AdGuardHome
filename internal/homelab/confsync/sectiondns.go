package confsync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
)

// Paths of the HTTP API for the DNS settings and for the protection.
const (
	pathDNSInfo    = "/control/dns_info"
	pathDNSConfig  = "/control/dns_config"
	pathProtection = "/control/protection"
)

// keepDNSMember returns true if the member name of the DNS settings is
// synchronized.
func keepDNSMember(name string) (ok bool) {
	switch name {
	case
		// A path of a file on the server itself.  A main server must never be
		// able to make a follower read a file.
		"upstream_dns_file",
		// The section of the protection carries these.
		"protection_enabled",
		"protection_disabled_until",
		// Not a setting: each server finds it in its own system.
		"default_local_ptr_upstreams":
		return false
	default:
		return true
	}
}

// dnsSettingsSection is the section with the DNS settings: upstream servers,
// rate limit, cache, blocking mode, and so on.
type dnsSettingsSection struct{}

// type check
var _ section = dnsSettingsSection{}

// name implements the [section] interface for dnsSettingsSection.
func (dnsSettingsSection) name() (n string) {
	return "dns_settings"
}

// read implements the [section] interface for dnsSettingsSection.
func (dnsSettingsSection) read(
	ctx context.Context,
	api *localapi.API,
) (state json.RawMessage, err error) {
	settings, err := getJSON[map[string]json.RawMessage](ctx, api, pathDNSInfo)
	if err != nil {
		return nil, err
	}

	return marshalDNSSettings(settings)
}

// isJSONValue returns true if data is the JSON value want.  Space around the
// value is ignored.
func isJSONValue(data json.RawMessage, want string) (ok bool) {
	return string(bytes.TrimSpace(data)) == want
}

// marshalDNSSettings returns the synchronized members of settings as JSON.  It
// changes settings.
func marshalDNSSettings(settings map[string]json.RawMessage) (state json.RawMessage, err error) {
	maps.DeleteFunc(settings, func(name string, _ json.RawMessage) (del bool) {
		return !keepDNSMember(name)
	})

	// The server only stores the addresses below when their mode is on.  It
	// keeps and shows the old values otherwise, and these can be different on
	// each server.  They have no effect, so they are not settings.
	if !isJSONValue(settings["blocking_mode"], `"custom_ip"`) {
		delete(settings, "blocking_ipv4")
		delete(settings, "blocking_ipv6")
	}

	if !isJSONValue(settings["edns_cs_use_custom"], `true`) {
		delete(settings, "edns_cs_custom_ip")
	}

	state, err = json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encoding the dns settings: %w", err)
	}

	return state, nil
}

// apply implements the [section] interface for dnsSettingsSection.
func (dnsSettingsSection) apply(
	ctx context.Context,
	api *localapi.API,
	want json.RawMessage,
	_ json.RawMessage,
) (err error) {
	settings := map[string]json.RawMessage{}
	err = json.Unmarshal(want, &settings)
	if err != nil {
		return fmt.Errorf("decoding the dns settings: %w", err)
	}

	// Remove the members again.  The bundle comes from the network, and the
	// call below changes each member that it gets.
	req, err := marshalDNSSettings(settings)
	if err != nil {
		return err
	}

	_, err = api.Do(ctx, http.MethodPost, pathDNSConfig, req)

	return err
}

// protectionTolerance is the largest difference between the ends of a pause on
// two servers for which the servers count as the same.  A follower starts its
// pause a moment after it reads the end of the pause of the main server.
const protectionTolerance = 5 * time.Second

// protectionState is the state of the section with the protection.
type protectionState struct {
	// DisabledUntil is the end of the pause.  It is nil if the protection is
	// on, or if it is off without an end.
	DisabledUntil *time.Time `json:"disabled_until,omitempty"`

	// Enabled is true if the protection is on.
	Enabled bool `json:"enabled"`
}

// pauseLeft returns the rest of the pause at the time now in full
// milliseconds.  It is zero if the state has no pause or the pause is over.
func (st protectionState) pauseLeft(now time.Time) (left time.Duration) {
	if st.Enabled || st.DisabledUntil == nil {
		return 0
	}

	return max(st.DisabledUntil.Sub(now).Truncate(time.Millisecond), 0)
}

// effective returns the state that a server with the state st has at the time
// now: the protection is on again when the pause is over.
func (st protectionState) effective(now time.Time) (eff protectionState) {
	switch {
	case st.Enabled:
		return protectionState{Enabled: true}
	case st.DisabledUntil == nil:
		return protectionState{}
	case st.pauseLeft(now) == 0:
		return protectionState{Enabled: true}
	default:
		return st
	}
}

// protectionSection is the section with the state of the protection: on, off,
// or off until a time.
type protectionSection struct {
	// now returns the current time.
	now func() (t time.Time)
}

// type check
var _ interface {
	section
	comparer
} = protectionSection{}

// name implements the [section] interface for protectionSection.
func (protectionSection) name() (n string) {
	return "protection"
}

// read implements the [section] interface for protectionSection.
func (protectionSection) read(
	ctx context.Context,
	api *localapi.API,
) (state json.RawMessage, err error) {
	type dnsInfo struct {
		DisabledUntil *time.Time `json:"protection_disabled_until"`
		Enabled       bool       `json:"protection_enabled"`
	}

	info, err := getJSON[dnsInfo](ctx, api, pathDNSInfo)
	if err != nil {
		return nil, err
	}

	state, err = json.Marshal(protectionState(info))
	if err != nil {
		return nil, fmt.Errorf("encoding the protection state: %w", err)
	}

	return state, nil
}

// decodeProtection decodes the state of the section with the protection.
func decodeProtection(data json.RawMessage) (st protectionState, err error) {
	err = json.Unmarshal(data, &st)
	if err != nil {
		return protectionState{}, fmt.Errorf("decoding the protection state: %w", err)
	}

	return st, nil
}

// same implements the [comparer] interface for protectionSection.  Two pauses
// are the same if their ends are near to each other, see
// [protectionTolerance].
func (s protectionSection) same(want, have json.RawMessage) (ok bool, err error) {
	w, err := decodeProtection(want)
	if err != nil {
		return false, err
	}

	h, err := decodeProtection(have)
	if err != nil {
		return false, err
	}

	now := s.now()
	w, h = w.effective(now), h.effective(now)

	switch {
	case w.Enabled != h.Enabled:
		return false, nil
	case w.DisabledUntil == nil || h.DisabledUntil == nil:
		return w.DisabledUntil == nil && h.DisabledUntil == nil, nil
	default:
		return w.DisabledUntil.Sub(*h.DisabledUntil).Abs() <= protectionTolerance, nil
	}
}

// apply implements the [section] interface for protectionSection.
func (s protectionSection) apply(
	ctx context.Context,
	api *localapi.API,
	want json.RawMessage,
	_ json.RawMessage,
) (err error) {
	st, err := decodeProtection(want)
	if err != nil {
		return err
	}

	now := s.now()
	st = st.effective(now)

	// The API takes the length of the pause in milliseconds.  Zero means no
	// end, so effective must come first: it sets a pause with no time left to
	// on.
	req := struct {
		Duration int64 `json:"duration"`
		Enabled  bool  `json:"enabled"`
	}{
		Duration: st.pauseLeft(now).Milliseconds(),
		Enabled:  st.Enabled,
	}

	_, err = api.Do(ctx, http.MethodPost, pathProtection, req)

	return err
}
