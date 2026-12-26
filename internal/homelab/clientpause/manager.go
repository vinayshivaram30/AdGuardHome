package clientpause

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// Paths of the HTTP API for the persistent clients.
const (
	pathClients      = "/control/clients"
	pathClientUpdate = "/control/clients/update"
)

// Times of the loop that ends the pauses.
const (
	// retryInterval is the time between two tries to put the settings of a
	// client back, and to look if the server is ready.
	retryInterval = 15 * time.Second

	// maxWait is the longest time that the loop sleeps.
	maxWait = 1 * time.Hour
)

// stateVersion is the version of the format of the state file.
const stateVersion = 1

// entry is one running pause.
type entry struct {
	// Until is the end of the pause.
	Until time.Time `json:"until"`

	// Saved are the settings of the client from before the pause, in the form
	// of the HTTP API.
	Saved json.RawMessage `json:"saved"`

	// Name is the name of the client at the start of the pause.
	Name string `json:"name"`
}

// state is the content of the state file.
type state struct {
	Pauses  []*entry `json:"pauses"`
	Version int      `json:"version"`
}

// Info is the description of a running pause for the callers.
type Info struct {
	// Until is the end of the pause.
	Until time.Time `json:"until"`

	// Name is the name of the client.
	Name string `json:"name"`

	// MinutesLeft is the rest of the pause in minutes, rounded up.
	MinutesLeft int `json:"minutes_left"`
}

// Manager starts and ends the pauses.  It is safe for concurrent use.
type Manager struct {
	logger *slog.Logger
	api    *localapi.API

	// now returns the current time.
	now func() (t time.Time)

	// wake tells the loop that the set of pauses has changed.
	wake chan struct{}

	// mu protects the fields below, and makes each change of a client one
	// step: no two calls change the same client at the same time.
	mu *sync.Mutex

	// pauses maps the name of a client to its running pause.
	pauses map[string]*entry

	// path is the path of the state file.
	path string

	// Counters for the metrics.
	started       uint64
	ended         uint64
	restoreErrors uint64
}

// NewManager returns a manager with the pauses of the state file at path.  m
// is never nil.  If the file is damaged, NewManager moves it away, returns the
// error, and m has no pauses.
func NewManager(
	l *slog.Logger,
	api *localapi.API,
	path string,
	now func() (t time.Time),
) (m *Manager, err error) {
	m = &Manager{
		logger: l,
		api:    api,
		now:    now,
		wake:   make(chan struct{}, 1),
		mu:     &sync.Mutex{},
		pauses: map[string]*entry{},
		path:   path,
	}

	err = m.load()
	if err != nil {
		// Keep the damaged file for the administrator.  A later change of the
		// pauses writes a new file.
		renameErr := os.Rename(path, path+".bad")

		return m, errors.WithDeferred(err, renameErr)
	}

	return m, nil
}

// load reads the state file.  A file that does not exist is not an error.
func (m *Manager) load() (err error) {
	// #nosec G304 -- The path comes from the environment of the process, which
	// the administrator of the machine sets.
	data, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("reading %q: %w", m.path, err)
	}

	st := &state{}
	err = json.Unmarshal(data, st)
	if err != nil {
		return fmt.Errorf("decoding %q: %w", m.path, err)
	}

	if st.Version != stateVersion {
		return fmt.Errorf("%q: version %d, want %d", m.path, st.Version, stateVersion)
	}

	for _, e := range st.Pauses {
		if e == nil || e.Name == "" || len(e.Saved) == 0 {
			return fmt.Errorf("%q: pause without a name or without settings", m.path)
		}

		m.pauses[e.Name] = e
	}

	return nil
}

// save writes the state file.  It writes a new file and then gives it the name
// of the state file, so that the file is never half written.  m.mu must be
// locked.
func (m *Manager) save() (err error) {
	st := &state{
		Pauses:  make([]*entry, 0, len(m.pauses)),
		Version: stateVersion,
	}
	for _, e := range m.pauses {
		st.Pauses = append(st.Pauses, e)
	}

	slices.SortFunc(st.Pauses, func(a, b *entry) (res int) { return cmp.Compare(a.Name, b.Name) })

	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the state: %w", err)
	}

	tmp := m.path + ".tmp"
	err = os.WriteFile(tmp, data, 0o600)
	if err != nil {
		return fmt.Errorf("writing the state: %w", err)
	}

	err = os.Rename(tmp, m.path)
	if err != nil {
		return fmt.Errorf("writing the state: %w", err)
	}

	return nil
}

// info returns the description of e for the callers.
func (m *Manager) info(e *entry) (i Info) {
	left := e.Until.Sub(m.now())
	minutes := int((left + time.Minute - 1) / time.Minute)

	return Info{
		Until:       e.Until,
		Name:        e.Name,
		MinutesLeft: max(minutes, 0),
	}
}

// List returns the running pauses, sorted by the name of the client.
func (m *Manager) List() (infos []Info) {
	m.mu.Lock()
	defer m.mu.Unlock()

	infos = make([]Info, 0, len(m.pauses))
	for _, e := range m.pauses {
		infos = append(infos, m.info(e))
	}

	slices.SortFunc(infos, func(a, b Info) (res int) { return cmp.Compare(a.Name, b.Name) })

	return infos
}

// Pause switches the blocking off for the client with the name for the time d
// from now.  If the client is paused already, Pause only sets the new end.  The
// error is [ErrNoClient] if no persistent client has the name.
func (m *Manager) Pause(ctx context.Context, name string, d time.Duration) (i Info, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	until := m.now().Add(d)

	e, ok := m.pauses[name]
	if ok {
		prev := e.Until
		e.Until = until

		err = m.save()
		if err != nil {
			e.Until = prev

			return Info{}, err
		}

		m.wakeLoop()

		return m.info(e), nil
	}

	cl, _, err := m.findClient(ctx, name, nil)
	if err != nil {
		return Info{}, err
	}

	saved, paused, err := pausedSettings(cl)
	if err != nil {
		return Info{}, err
	}

	// Write the pause to the file before the change of the client: if the
	// server stops between the two steps, the next start puts the settings
	// back.
	e = &entry{Until: until, Saved: saved, Name: name}
	m.pauses[name] = e

	err = m.save()
	if err == nil {
		err = m.update(ctx, name, paused)
	}

	if err != nil {
		delete(m.pauses, name)

		return Info{}, errors.WithDeferred(err, m.save())
	}

	m.started++
	m.wakeLoop()

	return m.info(e), nil
}

// Resume ends the pause of the client with the name now.  The error is
// [ErrNotPaused] if the client has no running pause.
func (m *Manager) Resume(ctx context.Context, name string) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	e, ok := m.pauses[name]
	if !ok {
		return ErrNotPaused
	}

	err = m.restore(ctx, e)
	if err != nil {
		m.restoreErrors++

		return err
	}

	delete(m.pauses, name)
	m.ended++

	return m.save()
}

// wakeLoop tells the loop to look at the pauses again.
func (m *Manager) wakeLoop() {
	select {
	case m.wake <- struct{}{}:
	default:
		// The loop has a signal already.
	}
}

// run ends the pauses at their end times until ctx is done.  It is intended to
// be used as a goroutine.
func (m *Manager) run(ctx context.Context) {
	defer slogutil.RecoverAndLog(ctx, m.logger)

	for {
		timer := time.NewTimer(m.endDue(ctx))

		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-m.wake:
			timer.Stop()
		case <-timer.C:
			// Go on.
		}
	}
}

// endDue ends the pauses whose time is over.  wait is the time until the loop
// must look again.
func (m *Manager) endDue(ctx context.Context) (wait time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	wait = maxWait

	var due []*entry
	for _, e := range m.pauses {
		left := e.Until.Sub(now)
		if left > 0 {
			wait = min(wait, left)
		} else {
			due = append(due, e)
		}
	}

	if len(due) == 0 {
		return wait
	}

	if !m.ready(ctx) {
		return min(wait, retryInterval)
	}

	for _, e := range due {
		err := m.restore(ctx, e)
		if err != nil {
			m.restoreErrors++
			wait = min(wait, retryInterval)
			m.logger.ErrorContext(ctx, "ending a pause", "client", e.Name, slogutil.KeyError, err)

			continue
		}

		delete(m.pauses, e.Name)
		m.ended++
		m.logger.InfoContext(ctx, "pause ended", "client", e.Name)
	}

	err := m.save()
	if err != nil {
		m.logger.ErrorContext(ctx, "writing the state file", slogutil.KeyError, err)
	}

	return wait
}

// ready returns true when the server can change its clients.  It cannot do
// that in two cases, which are not errors: the server adds the routes for the
// clients late in its start, and before its first-run setup it sends a
// redirect to the setup page.
func (m *Manager) ready(ctx context.Context) (ok bool) {
	_, err := m.api.Do(ctx, http.MethodGet, pathClients, nil)

	var apiErr *localapi.Error
	if !errors.As(err, &apiErr) {
		// No error, or an error that is not a refusal of the server.  Let the
		// caller go on and report it.
		return true
	}

	status := apiErr.Status()

	return status != http.StatusNotFound && status != http.StatusFound
}

// restore puts the saved settings of e back.  If the client has a new name,
// restore keeps the new name.  If the client does not exist any more, there is
// nothing to put back, and restore returns nil.
func (m *Manager) restore(ctx context.Context, e *entry) (err error) {
	ids, err := clientIDs(e.Saved)
	if err != nil {
		return err
	}

	_, name, err := m.findClient(ctx, e.Name, ids)
	if errors.Is(err, ErrNoClient) {
		m.logger.WarnContext(ctx, "paused client does not exist any more", "client", e.Name)

		return nil
	} else if err != nil {
		return err
	}

	data := e.Saved
	if name != e.Name {
		data, err = withName(e.Saved, name)
		if err != nil {
			return err
		}
	}

	return m.update(ctx, name, data)
}

// update sets the settings of the client with the name to data.
func (m *Manager) update(ctx context.Context, name string, data json.RawMessage) (err error) {
	req := struct {
		Name string          `json:"name"`
		Data json.RawMessage `json:"data"`
	}{
		Name: name,
		Data: data,
	}

	_, err = m.api.Do(ctx, http.MethodPost, pathClientUpdate, req)

	return err
}

// namedClient has the members of a persistent client that identify it.
type namedClient struct {
	Name string   `json:"name"`
	IDs  []string `json:"ids"`
}

// findClient returns the settings and the name of the persistent client with
// the name wantName.  If there is none and ids is not empty, findClient
// returns the client with exactly these identifiers: it is the same client
// with a new name.  The error is [ErrNoClient] if there is no such client.
func (m *Manager) findClient(
	ctx context.Context,
	wantName string,
	ids []string,
) (cl json.RawMessage, name string, err error) {
	resp, err := m.api.Do(ctx, http.MethodGet, pathClients, nil)
	if err != nil {
		return nil, "", err
	}

	list := struct {
		Clients []json.RawMessage `json:"clients"`
	}{}
	err = json.Unmarshal(resp, &list)
	if err != nil {
		return nil, "", fmt.Errorf("GET %s: decoding response: %w", pathClients, err)
	}

	var sameIDs json.RawMessage
	var sameIDsName string
	for _, item := range list.Clients {
		c := namedClient{}
		err = json.Unmarshal(item, &c)
		if err != nil {
			return nil, "", fmt.Errorf("GET %s: decoding client: %w", pathClients, err)
		}

		if c.Name == wantName {
			return item, c.Name, nil
		}

		if len(ids) > 0 && sameSet(ids, c.IDs) {
			sameIDs, sameIDsName = item, c.Name
		}
	}

	if sameIDs != nil {
		return sameIDs, sameIDsName, nil
	}

	return nil, "", ErrNoClient
}

// sameSet returns true if a and b have the same strings in any order.
func sameSet(a, b []string) (ok bool) {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)

	return slices.Equal(a, b)
}

// clientIDs returns the identifiers of the client with the settings data.
func clientIDs(data json.RawMessage) (ids []string, err error) {
	c := namedClient{}
	err = json.Unmarshal(data, &c)
	if err != nil {
		return nil, fmt.Errorf("decoding saved settings: %w", err)
	}

	return c.IDs, nil
}

// withName returns the settings data with the name name.
func withName(data json.RawMessage, name string) (renamed json.RawMessage, err error) {
	members := map[string]json.RawMessage{}
	err = json.Unmarshal(data, &members)
	if err != nil {
		return nil, fmt.Errorf("decoding saved settings: %w", err)
	}

	members["name"], err = json.Marshal(name)
	if err != nil {
		return nil, fmt.Errorf("encoding the name: %w", err)
	}

	return marshalMembers(members)
}

// marshalMembers encodes the members of the settings of a client.
func marshalMembers(members map[string]json.RawMessage) (data json.RawMessage, err error) {
	data, err = json.Marshal(members)
	if err != nil {
		return nil, fmt.Errorf("encoding settings: %w", err)
	}

	return data, nil
}

// pausedSettings returns two forms of the settings cl of a client: saved, to
// put back at the end of the pause, and paused, with all blocking off.
func pausedSettings(cl json.RawMessage) (saved, paused json.RawMessage, err error) {
	members := map[string]json.RawMessage{}
	err = json.Unmarshal(cl, &members)
	if err != nil {
		return nil, nil, fmt.Errorf("decoding client: %w", err)
	}

	// The server adds these members to its answers.  They are not settings.
	delete(members, "whois_info")
	delete(members, "disallowed")
	delete(members, "disallowed_rule")

	saved, err = marshalMembers(members)
	if err != nil {
		return nil, nil, err
	}

	// The client uses its own settings, and all of them are off.  With the
	// filtering off, the server also does not use the DNS rewrites for the
	// client.
	for name, value := range map[string]string{
		"use_global_settings":         `false`,
		"filtering_enabled":           `false`,
		"parental_enabled":            `false`,
		"safebrowsing_enabled":        `false`,
		"safe_search":                 `{"enabled":false}`,
		"use_global_blocked_services": `false`,
		"blocked_services":            `[]`,
	} {
		members[name] = json.RawMessage(value)
	}

	paused, err = marshalMembers(members)
	if err != nil {
		return nil, nil, err
	}

	return saved, paused, nil
}

// writeMetrics writes the metrics of the pauses to b.
func (m *Manager) writeMetrics(b *strings.Builder) {
	m.mu.Lock()
	defer m.mu.Unlock()

	const prefix = metrics.Namespace + "_clientpause_"

	name := prefix + "active"
	metrics.WriteHeader(b, name, "Clients with a running pause of the blocking.", "gauge")
	metrics.WriteSample(b, name, "", strconv.Itoa(len(m.pauses)))

	name = prefix + "started_total"
	metrics.WriteHeader(b, name, "Pauses that were started.", "counter")
	metrics.WriteSample(b, name, "", strconv.FormatUint(m.started, 10))

	name = prefix + "ended_total"
	metrics.WriteHeader(b, name, "Pauses that were ended, at their time or by a call.", "counter")
	metrics.WriteSample(b, name, "", strconv.FormatUint(m.ended, 10))

	name = prefix + "restore_errors_total"
	metrics.WriteHeader(b, name, "Errors while the settings of a client were put back.", "counter")
	metrics.WriteSample(b, name, "", strconv.FormatUint(m.restoreErrors, 10))
}
