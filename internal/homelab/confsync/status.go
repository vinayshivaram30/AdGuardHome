package confsync

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
)

// Results of a round of a follower.
const (
	roundUnchanged      = "unchanged"
	roundApplied        = "applied"
	roundFailed         = "failed"
	roundVersionDiffers = "version_differs"
	roundNotReady       = "not_ready"
)

// roundResults are all results of a round, in the order of the page with the
// metrics.
var roundResults = []string{
	roundUnchanged,
	roundApplied,
	roundFailed,
	roundVersionDiffers,
	roundNotReady,
}

// Results of a request for the bundle on the main server.
const (
	requestSent       = "sent"
	requestNotChanged = "not_changed"
	requestRefused    = "refused"
	requestFailed     = "failed"
)

// requestResults are all results of a request, in the order of the page with
// the metrics.
var requestResults = []string{
	requestSent,
	requestNotChanged,
	requestRefused,
	requestFailed,
}

// status holds the counters of the synchronization.  It is safe for concurrent
// use.
type status struct {
	// mu protects all fields below.
	mu *sync.Mutex

	// lastSuccess is the time of the last round in which the follower was the
	// same as the main server at the end.
	lastSuccess time.Time

	// rounds maps the result of a round to the number of rounds.
	rounds map[string]uint64

	// requests maps the result of a request to the number of requests.
	requests map[string]uint64

	// sectionErrors maps the name of a section to the number of its errors.
	sectionErrors map[string]uint64

	// role is the role of this server.
	role string

	// inSync is true if the last round ended with the follower the same as the
	// main server.
	inSync bool
}

// newStatus returns the counters for a server with the role role.
func newStatus(role string) (st *status) {
	return &status{
		mu:            &sync.Mutex{},
		rounds:        map[string]uint64{},
		requests:      map[string]uint64{},
		sectionErrors: map[string]uint64{},
		role:          role,
	}
}

// addRound counts a round with the result res that ended at now.
func (st *status) addRound(res string, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()

	st.rounds[res]++

	st.inSync = res == roundUnchanged || res == roundApplied
	if st.inSync {
		st.lastSuccess = now
	}
}

// addRequest counts a request for the bundle with the result res.
func (st *status) addRequest(res string) {
	st.mu.Lock()
	defer st.mu.Unlock()

	st.requests[res]++
}

// addSectionError counts an error of the section with the name name.
func (st *status) addSectionError(name string) {
	st.mu.Lock()
	defer st.mu.Unlock()

	st.sectionErrors[name]++
}

// type check
var _ metrics.WriteFunc = (*status)(nil).writeMetrics

// writeMetrics writes the metrics of the synchronization to b.
func (st *status) writeMetrics(b *strings.Builder) {
	st.mu.Lock()
	defer st.mu.Unlock()

	name := metrics.Namespace + "_sync_role"
	metrics.WriteHeader(b, name, "Role of this server in the synchronization. The value is always 1.", "gauge")
	metrics.WriteSample(b, name, metrics.Labels("role", st.role), "1")

	switch st.role {
	case RoleMain:
		st.writeMainMetrics(b)
	case RoleFollower:
		st.writeFollowerMetrics(b)
	}
}

// writeMainMetrics writes the metrics of the main server to b.  st.mu must be
// locked.
func (st *status) writeMainMetrics(b *strings.Builder) {
	name := metrics.Namespace + "_sync_bundle_requests_total"
	metrics.WriteHeader(b, name, "Requests of followers for the bundle, by result.", "counter")
	for _, res := range requestResults {
		metrics.WriteSample(b, name, metrics.Labels("result", res), formatUint(st.requests[res]))
	}
}

// writeFollowerMetrics writes the metrics of a follower to b.  st.mu must be
// locked.
func (st *status) writeFollowerMetrics(b *strings.Builder) {
	name := metrics.Namespace + "_sync_in_sync"
	metrics.WriteHeader(
		b,
		name,
		"1 if the settings were the same as on the main server at the end of the last round.",
		"gauge",
	)
	metrics.WriteSample(b, name, "", formatBool(st.inSync))

	name = metrics.Namespace + "_sync_last_success_timestamp_seconds"
	metrics.WriteHeader(
		b,
		name,
		"Unix time of the last round that ended with the same settings as on the main server. 0 if none.",
		"gauge",
	)
	metrics.WriteSample(b, name, "", formatUnix(st.lastSuccess))

	name = metrics.Namespace + "_sync_rounds_total"
	metrics.WriteHeader(b, name, "Rounds of the synchronization, by result.", "counter")
	for _, res := range roundResults {
		metrics.WriteSample(b, name, metrics.Labels("result", res), formatUint(st.rounds[res]))
	}

	name = metrics.Namespace + "_sync_section_errors_total"
	metrics.WriteHeader(b, name, "Errors while a section of the settings was read or applied.", "counter")
	for _, s := range allSections() {
		sectionName := s.name()
		metrics.WriteSample(
			b,
			name,
			metrics.Labels("section", sectionName),
			formatUint(st.sectionErrors[sectionName]),
		)
	}
}

// formatUint returns the text of the sample value v.
func formatUint(v uint64) (s string) {
	return strconv.FormatUint(v, 10)
}

// formatBool returns the text of the sample value v.
func formatBool(v bool) (s string) {
	if v {
		return "1"
	}

	return "0"
}

// formatUnix returns the text of the sample value for the time t, in seconds.
// The zero time gives "0".
func formatUnix(t time.Time) (s string) {
	if t.IsZero() {
		return "0"
	}

	return strconv.FormatInt(t.Unix(), 10)
}
