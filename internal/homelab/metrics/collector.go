package metrics

import (
	"io"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/stats"
	"github.com/AdguardTeam/dnsproxy/proxy"
)

// Namespace is the prefix of the names of all metrics of the fork.
const Namespace = "dnshome"

// namespace is the short form of [Namespace] for this package.
const namespace = Namespace

// maxUpstreams is the maximum number of upstreams that get a label value of
// their own.  The upstreams above the limit are counted together under
// [otherUpstream], so that the size of the page has a bound.
const maxUpstreams = 32

// Values of the label "upstream" that do not come from an address.
const (
	otherUpstream   = "other"
	unknownUpstream = "unknown"
)

// stampScheme is the URL scheme of a DNS stamp.  A stamp is one encoded string
// that holds the whole configuration of an upstream, so no part of it is shown.
const stampScheme = "sdns"

// contentType is the content type of the Prometheus text format, version 0.0.4.
const contentType = "text/plain; version=0.0.4; charset=utf-8"

// resultLabels maps a [stats.Result] to the value of the label "result".  The
// index 0 is for a result that this package does not know.
var resultLabels = [...]string{
	0:                   "unknown",
	stats.RNotFiltered:  "allowed",
	stats.RFiltered:     "blocked",
	stats.RSafeBrowsing: "blocked_safebrowsing",
	stats.RSafeSearch:   "rewritten_safesearch",
	stats.RParental:     "blocked_parental",
}

// durationBuckets are the upper bounds, in seconds, of the buckets of the
// histogram of the processing time.  The bucket "+Inf" is not in the list.
var durationBuckets = [...]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// upstreamCounters are the counters of one upstream.
type upstreamCounters struct {
	// queries is the number of lookups that were sent to the upstream.
	queries atomic.Uint64

	// errors is the number of those lookups that failed.
	errors atomic.Uint64

	// successes is the number of those lookups that got an answer.
	successes atomic.Uint64

	// durationNs is the sum of the durations of the successful lookups, in
	// nanoseconds.
	durationNs atomic.Uint64
}

// Collector counts the processed DNS requests.  It is safe for concurrent use.
// A Collector must be created with [New] and must not be copied.
type Collector struct {
	// startTime is the time at which the counters started.
	startTime time.Time

	// upstreamsMu protects upstreams.
	upstreamsMu *sync.RWMutex

	// upstreams maps the value of the label "upstream" to its counters.
	upstreams map[string]*upstreamCounters

	// version, channel, and goVersion are the values of the labels of the
	// build information.
	version   string
	channel   string
	goVersion string

	// queries are the numbers of requests, with the index of [resultLabels].
	queries [len(resultLabels)]atomic.Uint64

	// buckets are the numbers of requests in each bucket of the histogram of
	// the processing time.  They are not cumulative.  The last item is the
	// bucket "+Inf".
	buckets [len(durationBuckets) + 1]atomic.Uint64

	// durationNs is the sum of the processing times, in nanoseconds.
	durationNs atomic.Uint64

	// cacheHits is the number of answers that came from the DNS cache.
	cacheHits atomic.Uint64

	// extrasMu protects extras.
	extrasMu *sync.RWMutex

	// extras write the metrics of other packages of the fork.
	extras []WriteFunc
}

// WriteFunc writes complete metrics to b with [WriteHeader] and [WriteSample].
// It must be safe for concurrent use.
type WriteFunc func(b *strings.Builder)

// AddWriter adds f to the page.  The metrics of f come after the metrics of
// the collector, in the order of the calls of AddWriter.  f must not be nil.
func (c *Collector) AddWriter(f WriteFunc) {
	c.extrasMu.Lock()
	defer c.extrasMu.Unlock()

	c.extras = append(c.extras, f)
}

// New returns a collector with all counters at zero.  ver and channel are shown
// as the build information, and start is shown as the start time.
func New(ver, channel string, start time.Time) (c *Collector) {
	return &Collector{
		startTime:   start,
		upstreamsMu: &sync.RWMutex{},
		upstreams:   map[string]*upstreamCounters{},
		extrasMu:    &sync.RWMutex{},
		version:     ver,
		channel:     channel,
		goVersion:   runtime.Version(),
	}
}

// Observe counts one processed request.  It does nothing if e is nil.
func (c *Collector) Observe(e *stats.Entry) {
	if e == nil {
		return
	}

	c.queries[resultIndex(e.Result)].Add(1)
	c.observeDuration(e.ProcessingTime)

	for _, us := range e.UpstreamStats {
		c.observeUpstream(us)
	}
}

// resultIndex returns the index of r in [resultLabels].
func resultIndex(r stats.Result) (idx int) {
	if r <= 0 || int(r) >= len(resultLabels) {
		return 0
	}

	return int(r)
}

// observeDuration adds the processing time d to the histogram.
func (c *Collector) observeDuration(d time.Duration) {
	d = max(d, 0)

	idx := len(durationBuckets)
	for i, upperBound := range durationBuckets {
		if d.Seconds() <= upperBound {
			idx = i

			break
		}
	}

	c.buckets[idx].Add(1)
	c.durationNs.Add(uint64(d))
}

// observeUpstream counts one item of the upstream statistics of a request.  It
// does nothing if us is nil.
func (c *Collector) observeUpstream(us *proxy.UpstreamStatistics) {
	if us == nil {
		return
	}

	if us.IsCached {
		c.cacheHits.Add(1)

		return
	}

	counters := c.upstream(upstreamLabel(us.Address))
	counters.queries.Add(1)

	if us.Error != nil {
		counters.errors.Add(1)

		return
	}

	counters.successes.Add(1)
	counters.durationNs.Add(uint64(max(us.QueryDuration, 0)))
}

// upstream returns the counters for the label value label.  It creates them if
// necessary.  When the limit of label values is reached, it returns the
// counters of [otherUpstream].
func (c *Collector) upstream(label string) (counters *upstreamCounters) {
	c.upstreamsMu.RLock()
	counters, ok := c.upstreams[label]
	c.upstreamsMu.RUnlock()

	if ok {
		return counters
	}

	c.upstreamsMu.Lock()
	defer c.upstreamsMu.Unlock()

	if _, ok = c.upstreams[label]; !ok && len(c.upstreams) >= maxUpstreams {
		label = otherUpstream
	}

	counters, ok = c.upstreams[label]
	if !ok {
		counters = &upstreamCounters{}
		c.upstreams[label] = counters
	}

	return counters
}

// upstreamLabel returns the value of the label "upstream" for the address addr
// of an upstream.  For an address that is a URL it keeps only the scheme and
// the host, because the rest can contain an identifier of the user's account
// at the DNS provider.
func upstreamLabel(addr string) (label string) {
	if addr == "" {
		return unknownUpstream
	}

	scheme, _, isURL := strings.Cut(addr, "://")
	if !isURL {
		return addr
	}

	if scheme == stampScheme {
		return scheme
	}

	u, err := url.Parse(addr)
	if err != nil || u.Host == "" {
		return scheme
	}

	return scheme + "://" + u.Host
}

// type check
var _ io.WriterTo = (*Collector)(nil)

// WriteTo implements the [io.WriterTo] interface for *Collector.  It writes
// all metrics in the Prometheus text format.
func (c *Collector) WriteTo(w io.Writer) (n int64, err error) {
	b := &strings.Builder{}

	c.writeInfo(b)
	c.writeQueries(b)
	c.writeDurations(b)
	c.writeUpstreams(b)
	c.writeExtras(b)

	written, err := io.WriteString(w, b.String())

	return int64(written), err
}

// writeInfo writes the build information and the start time to b.
func (c *Collector) writeInfo(b *strings.Builder) {
	name := namespace + "_build_info"
	writeHeader(b, name, "Build information of the server. The value is always 1.", "gauge")
	writeSample(b, name, labels(
		"version", c.version,
		"channel", c.channel,
		"goversion", c.goVersion,
	), "1")

	name = namespace + "_start_time_seconds"
	writeHeader(b, name, "Unix time at which the counters of this page started.", "gauge")
	writeSample(b, name, "", formatSeconds(c.startTime.UnixNano()))
}

// writeQueries writes the numbers of requests and of cache hits to b.
func (c *Collector) writeQueries(b *strings.Builder) {
	name := namespace + "_dns_queries_total"
	writeHeader(b, name, "DNS requests processed, by result.", "counter")

	for i, label := range resultLabels {
		v := c.queries[i].Load()
		if i == 0 && v == 0 {
			// Do not show the label for unknown results until there is one.
			continue
		}

		writeSample(b, name, labels("result", label), formatUint(v))
	}

	name = namespace + "_dns_cache_hits_total"
	writeHeader(b, name, "DNS answers that came from the cache of the server.", "counter")
	writeSample(b, name, "", formatUint(c.cacheHits.Load()))
}

// writeDurations writes the histogram of the processing time to b.
func (c *Collector) writeDurations(b *strings.Builder) {
	name := namespace + "_dns_processing_seconds"
	writeHeader(b, name, "Time to process a DNS request, in seconds.", "histogram")

	// Read the sum first, so that it is never ahead of the count.
	sum := c.durationNs.Load()

	var cumulative uint64
	for i, upperBound := range durationBuckets {
		cumulative += c.buckets[i].Load()
		le := strconv.FormatFloat(upperBound, 'g', -1, 64)
		writeSample(b, name+"_bucket", labels("le", le), formatUint(cumulative))
	}

	cumulative += c.buckets[len(durationBuckets)].Load()
	writeSample(b, name+"_bucket", labels("le", "+Inf"), formatUint(cumulative))
	writeSample(b, name+"_sum", "", formatSeconds(int64(sum)))
	writeSample(b, name+"_count", "", formatUint(cumulative))
}

// upstreamSnapshot is a copy of the counters of one upstream.
type upstreamSnapshot struct {
	label      string
	queries    uint64
	errors     uint64
	successes  uint64
	durationNs uint64
}

// snapshotUpstreams returns copies of the counters of all upstreams, sorted by
// label.
func (c *Collector) snapshotUpstreams() (snapshots []upstreamSnapshot) {
	c.upstreamsMu.RLock()
	defer c.upstreamsMu.RUnlock()

	snapshots = make([]upstreamSnapshot, 0, len(c.upstreams))
	for label, counters := range c.upstreams {
		snapshots = append(snapshots, upstreamSnapshot{
			label:      label,
			queries:    counters.queries.Load(),
			errors:     counters.errors.Load(),
			successes:  counters.successes.Load(),
			durationNs: counters.durationNs.Load(),
		})
	}

	slices.SortFunc(snapshots, func(a, b upstreamSnapshot) (res int) {
		return strings.Compare(a.label, b.label)
	})

	return snapshots
}

// writeUpstreams writes the counters of the upstreams to b.
func (c *Collector) writeUpstreams(b *strings.Builder) {
	snapshots := c.snapshotUpstreams()

	name := namespace + "_upstream_queries_total"
	writeHeader(b, name, "DNS lookups sent to an upstream server. Cache hits are not included.", "counter")
	for _, s := range snapshots {
		writeSample(b, name, labels("upstream", s.label), formatUint(s.queries))
	}

	name = namespace + "_upstream_errors_total"
	writeHeader(b, name, "DNS lookups sent to an upstream server that failed.", "counter")
	for _, s := range snapshots {
		writeSample(b, name, labels("upstream", s.label), formatUint(s.errors))
	}

	name = namespace + "_upstream_query_seconds"
	writeHeader(b, name, "Time of a successful lookup at an upstream server, in seconds.", "summary")
	for _, s := range snapshots {
		l := labels("upstream", s.label)
		writeSample(b, name+"_sum", l, formatSeconds(int64(s.durationNs)))
		writeSample(b, name+"_count", l, formatUint(s.successes))
	}
}

// writeExtras writes the metrics of the functions added with AddWriter to b.
func (c *Collector) writeExtras(b *strings.Builder) {
	c.extrasMu.RLock()
	defer c.extrasMu.RUnlock()

	for _, f := range c.extras {
		f(b)
	}
}

// WriteHeader writes the lines "# HELP" and "# TYPE" of a metric to b.  typ is
// a metric type of the Prometheus text format, for example "counter".
func WriteHeader(b *strings.Builder, name, help, typ string) {
	writeHeader(b, name, help, typ)
}

// WriteSample writes one sample line to b.  lbls is either empty or the result
// of [Labels].
func WriteSample(b *strings.Builder, name, lbls, value string) {
	writeSample(b, name, lbls, value)
}

// Labels returns the label part of a sample line.  kv are pairs of a label name
// and a label value.  The values are escaped.
func Labels(kv ...string) (lbls string) {
	return labels(kv...)
}

// writeHeader writes the lines "# HELP" and "# TYPE" of a metric to b.
func writeHeader(b *strings.Builder, name, help, typ string) {
	b.WriteString("# HELP ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(help)
	b.WriteString("\n# TYPE ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(typ)
	b.WriteByte('\n')
}

// writeSample writes one sample line to b.  lbls is either empty or the result
// of [labels].
func writeSample(b *strings.Builder, name, lbls, value string) {
	b.WriteString(name)
	b.WriteString(lbls)
	b.WriteByte(' ')
	b.WriteString(value)
	b.WriteByte('\n')
}

// labelEscaper escapes a label value as the Prometheus text format requires.
var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// labels returns the label part of a sample line.  kv are pairs of a label name
// and a label value.
func labels(kv ...string) (lbls string) {
	b := &strings.Builder{}
	b.WriteByte('{')

	for i := 0; i+1 < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}

		b.WriteString(kv[i])
		b.WriteString(`="`)
		_, _ = labelEscaper.WriteString(b, kv[i+1])
		b.WriteByte('"')
	}

	b.WriteByte('}')

	return b.String()
}

// formatUint returns the text of the sample value v.
func formatUint(v uint64) (s string) {
	return strconv.FormatUint(v, 10)
}

// formatSeconds returns the text of the sample value for ns nanoseconds, in
// seconds.
func formatSeconds(ns int64) (s string) {
	return strconv.FormatFloat(float64(ns)/float64(time.Second), 'g', -1, 64)
}

// type check
var _ http.Handler = (*Collector)(nil)

// ServeHTTP implements the [http.Handler] interface for *Collector.  It serves
// the page with the metrics.
func (c *Collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)

		return
	}

	w.Header().Set("Content-Type", contentType)

	// The error can only be a failure to write to the client, which is not
	// useful to report.
	_, _ = c.WriteTo(w)
}
