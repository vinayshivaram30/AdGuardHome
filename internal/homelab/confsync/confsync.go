// Package confsync is a part of the home-lab fork and does not exist upstream.
// It keeps the settings of several servers the same.
//
// One server is the main server.  The settings are changed there.  Each other
// server is a follower.  A follower fetches a bundle with the settings from the
// main server at a fixed interval and applies the differences to itself.
//
// Both sides use the HTTP API of the server, the one that the admin page uses,
// but they call its handlers inside the process.  So a setting that comes from
// the main server goes through the same checks as a setting that a user changes
// in the admin page, and no admin password leaves a machine.
//
// The package is off unless the environment variable [EnvRole] is set.  See
// FORK.md for the settings and for the list of what is and is not synchronized.
package confsync

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/AdGuardHome/internal/version"
	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// SchemaVersion is the version of the format of the bundle.  A follower only
// applies a bundle with its own schema version.
//
// History:
//
//   - 1: custom rules, blocked services, safe search, browsing security,
//     parental control, access lists.
//   - 2: adds filter lists, DNS rewrites, and clients.
//   - 3: adds DNS settings, protection state, and the settings of the query
//     log and of the statistics.
const SchemaVersion = 3

// BundlePath is the path of the bundle on the listener of the main server.
const BundlePath = "/sync/v1/bundle"

// Names of the environment variables with the settings.
const (
	// EnvRole is the role of the server: [RoleMain] or [RoleFollower].  The
	// package is off when the variable is empty.
	EnvRole = "DNSHOME_SYNC_ROLE"

	// EnvTokenFile is the path of the file with the shared token.
	EnvTokenFile = "DNSHOME_SYNC_TOKEN_FILE"

	// EnvAddr is the address that the main server listens on, for example
	// "0.0.0.0:9618".
	EnvAddr = "DNSHOME_SYNC_ADDR"

	// EnvMainURL is the base URL of the main server for a follower, for
	// example "http://beacon:9618".
	EnvMainURL = "DNSHOME_SYNC_MAIN_URL"

	// EnvInterval is the time between two rounds of a follower, for example
	// "15s".
	EnvInterval = "DNSHOME_SYNC_INTERVAL"
)

// Roles of a server.
const (
	RoleMain     = "main"
	RoleFollower = "follower"
)

// Limits of the settings.
const (
	// MinTokenLen is the minimum length of the token in bytes.
	MinTokenLen = 32

	// DefaultInterval is the interval of a follower when [EnvInterval] is
	// empty.
	DefaultInterval = 15 * time.Second

	// MinInterval and MaxInterval are the limits of the interval.
	MinInterval = 5 * time.Second
	MaxInterval = 1 * time.Hour
)

// Config is the configuration of the package.
type Config struct {
	// MainURL is the base URL of the main server.  It is only used by a
	// follower.
	MainURL *url.URL

	// Role is the role of this server.
	Role string

	// Token is the shared token.
	Token string

	// Addr is the address to listen on.  It is only used by the main server.
	Addr string

	// Version is the version of this server.
	Version string

	// Interval is the time between two rounds.  It is only used by a
	// follower.
	Interval time.Duration
}

// ConfigFromEnv returns the configuration from the environment.  It returns nil
// without an error when the package is off.
func ConfigFromEnv() (c *Config, err error) {
	role := os.Getenv(EnvRole)
	if role == "" {
		return nil, nil
	}

	c = &Config{
		Role:    role,
		Version: version.Version(),
	}

	c.Token, err = readToken(os.Getenv(EnvTokenFile))
	if err != nil {
		return nil, err
	}

	switch role {
	case RoleMain:
		err = c.setMainFromEnv()
	case RoleFollower:
		err = c.setFollowerFromEnv()
	default:
		err = fmt.Errorf("%s: bad role %q, want %q or %q", EnvRole, role, RoleMain, RoleFollower)
	}

	if err != nil {
		return nil, err
	}

	return c, nil
}

// setMainFromEnv sets the fields of the main server from the environment.
func (c *Config) setMainFromEnv() (err error) {
	c.Addr = os.Getenv(EnvAddr)
	if c.Addr == "" {
		return fmt.Errorf("%s: must be set for the role %q", EnvAddr, RoleMain)
	}

	return nil
}

// setFollowerFromEnv sets the fields of a follower from the environment.
func (c *Config) setFollowerFromEnv() (err error) {
	c.MainURL, err = parseMainURL(os.Getenv(EnvMainURL))
	if err != nil {
		return fmt.Errorf("%s: %w", EnvMainURL, err)
	}

	c.Interval, err = parseInterval(os.Getenv(EnvInterval))
	if err != nil {
		return fmt.Errorf("%s: %w", EnvInterval, err)
	}

	return nil
}

// readToken reads the token from the file at path.
func readToken(path string) (token string, err error) {
	if path == "" {
		return "", fmt.Errorf("%s: must be set", EnvTokenFile)
	}

	// #nosec G304 -- The path comes from the environment of the process, which
	// the administrator of the machine sets.
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: reading token: %w", EnvTokenFile, err)
	}

	token = strings.TrimSpace(string(data))
	if len(token) < MinTokenLen {
		return "", fmt.Errorf(
			"%s: token has %d bytes, want at least %d",
			EnvTokenFile,
			len(token),
			MinTokenLen,
		)
	}

	return token, nil
}

// parseMainURL parses the base URL of the main server.
func parseMainURL(s string) (u *url.URL, err error) {
	if s == "" {
		return nil, errors.Error("must be set for the role follower")
	}

	u, err = url.Parse(s)
	if err != nil {
		return nil, err
	}

	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("bad url %q: want http://host:port", s)
	}

	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return nil, fmt.Errorf("bad url %q: want only scheme, host, and port", s)
	}

	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// parseInterval parses the interval of a follower.
func parseInterval(s string) (ivl time.Duration, err error) {
	if s == "" {
		return DefaultInterval, nil
	}

	ivl, err = time.ParseDuration(s)
	if err != nil {
		return 0, err
	}

	if ivl < MinInterval || ivl > MaxInterval {
		return 0, fmt.Errorf("%s is out of range: want %s to %s", ivl, MinInterval, MaxInterval)
	}

	return ivl, nil
}

// StartFromEnv starts the main server or the follower, as the environment
// says.  api is the handler with the HTTP API of this server, without the
// authentication.  l and api must not be nil.
//
// It never stops the DNS server: when the settings are bad or the listener
// cannot start, the error is logged and the server continues without the
// synchronization.
func StartFromEnv(ctx context.Context, l *slog.Logger, api http.Handler) {
	conf, err := ConfigFromEnv()
	if err != nil {
		l.ErrorContext(ctx, "bad settings; continuing without synchronization", slogutil.KeyError, err)

		return
	}

	if conf == nil {
		l.DebugContext(ctx, "synchronization is off", "env", EnvRole)

		return
	}

	st := newStatus(conf.Role)
	metrics.Default().AddWriter(st.writeMetrics)

	local := localapi.New(api)

	switch conf.Role {
	case RoleMain:
		var srv *MainServer
		srv, err = StartMain(ctx, l, conf, local, st)
		if err != nil {
			l.ErrorContext(ctx, "starting; continuing without synchronization", slogutil.KeyError, err)

			return
		}

		l.InfoContext(ctx, "serving the bundle", "addr", srv.Addr(), "path", BundlePath)
	case RoleFollower:
		f := newFollower(l, conf, local, st)
		go f.run(ctx)

		l.InfoContext(ctx, "following", "main", conf.MainURL, "interval", conf.Interval)
	}
}
