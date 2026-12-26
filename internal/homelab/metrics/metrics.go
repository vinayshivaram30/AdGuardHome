// Package metrics is a part of the home-lab fork and does not exist upstream.
// It counts the DNS requests that the server has processed and shows the
// numbers in the Prometheus text format on an HTTP listener of its own.
//
// The package is off by default.  It only listens when the environment variable
// [EnvAddr] is set, for example:
//
//	DNSHOME_METRICS_ADDR=0.0.0.0:9617
//
// The listener has no authentication, so the page shows numbers only.  It never
// shows a client address or a domain name, and it shows only the scheme and the
// host of an upstream, never the path of its URL.  Limit the access to the port
// with the network settings of the host.
//
// The counters start at zero when the process starts.  They count the same
// entries that the statistics module receives, so a request that the statistics
// ignore (an ignored domain or an ignored client) is not counted here either.
// The setting that turns the statistics off does not turn these counters off.
package metrics

import (
	"sync"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/version"
)

// defaultCollector creates the collector of the process on first use.
var defaultCollector = sync.OnceValue(func() (c *Collector) {
	return New(version.Version(), version.Channel(), time.Now())
})

// Default returns the collector of the process.  It is the one that
// [WrapStats] feeds and that [StartFromEnv] serves.
func Default() (c *Collector) {
	return defaultCollector()
}
