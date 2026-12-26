// Package clientpause switches the blocking off for one persistent client for
// a set time, and switches it on again at the end of that time.
//
// AdGuard Home has a pause with a timer for all clients only.  This package
// adds a pause for one client.  It does not change the code that filters.  It
// uses the settings that each persistent client already has: it keeps a copy
// of the settings of the client, sets the switches of the client to off
// through the HTTP API of the server, inside the process, and puts the copy
// back at the end.  The synchronization of the fork carries the changed
// settings to the followers.
//
// The function is off unless the environment has [EnvAddr].  It runs on the
// main server only.
package clientpause

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/AdGuardHome/internal/homelab/metrics"
	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// Names of the environment variables with the settings.
const (
	// EnvAddr is the address to listen on for the control calls, for example
	// "0.0.0.0:9619".  The function is off if it is empty.
	EnvAddr = "DNSHOME_CONTROL_ADDR"

	// EnvTokenFile is the path of the file with the token for the control
	// calls.  It is not the token of the synchronization.
	EnvTokenFile = "DNSHOME_CONTROL_TOKEN_FILE"

	// EnvStateFile is the absolute path of the file in which the running
	// pauses are kept.
	EnvStateFile = "DNSHOME_CONTROL_STATE_FILE"
)

// The role of the synchronization decides if this server can pause clients.
const (
	envSyncRole  = "DNSHOME_SYNC_ROLE"
	roleFollower = "follower"
)

// MinTokenLen is the minimum length of the token in bytes.
const MinTokenLen = 32

// Limits of the length of a pause in minutes.
const (
	MinMinutes = 1
	MaxMinutes = 240
)

// Config is the configuration of the control function.
type Config struct {
	// Addr is the address to listen on.
	Addr string

	// Token is the secret that each control call must have.
	Token string

	// StateFile is the path of the file with the running pauses.
	StateFile string
}

// ConfigFromEnv returns the configuration from the environment.  c is nil if
// the function is off.
func ConfigFromEnv() (c *Config, err error) {
	addr := os.Getenv(EnvAddr)
	if addr == "" {
		return nil, nil
	}

	if os.Getenv(envSyncRole) == roleFollower {
		// A follower takes the settings of its clients from the main server,
		// so a pause that starts on a follower is put back at once.
		return nil, fmt.Errorf("%s: a follower cannot pause clients; use the main server", EnvAddr)
	}

	_, _, err = net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvAddr, err)
	}

	token, err := readToken(os.Getenv(EnvTokenFile))
	if err != nil {
		return nil, err
	}

	stateFile := os.Getenv(EnvStateFile)
	if !filepath.IsAbs(stateFile) {
		return nil, fmt.Errorf("%s: %q is not an absolute path", EnvStateFile, stateFile)
	}

	return &Config{
		Addr:      addr,
		Token:     token,
		StateFile: stateFile,
	}, nil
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

// StartFromEnv starts the control function if the environment asks for it.
// api must be the handler with the routes of the HTTP API of this server
// without the authentication.  An error does not stop the server: it is
// written to the log, and the server continues without the function.
func StartFromEnv(ctx context.Context, l *slog.Logger, api http.Handler) {
	conf, err := ConfigFromEnv()
	if err != nil {
		l.ErrorContext(ctx, "bad settings; continuing without client pauses", slogutil.KeyError, err)

		return
	}

	if conf == nil {
		l.DebugContext(ctx, "client pauses are off", "env", EnvAddr)

		return
	}

	m, err := NewManager(l, localapi.New(api), conf.StateFile, time.Now)
	if err != nil {
		// Continue: the pauses of the file are lost, but new pauses work.
		l.ErrorContext(ctx, "reading the state file", slogutil.KeyError, err)
	}

	metrics.Default().AddWriter(m.writeMetrics)

	go m.run(ctx)

	srv, err := StartServer(ctx, l, conf, m)
	if err != nil {
		// The loop of the manager still ends the pauses of the state file.
		l.ErrorContext(ctx, "starting; continuing without control calls", slogutil.KeyError, err)

		return
	}

	l.InfoContext(ctx, "serving control calls", "addr", srv.Addr(), "pauses", len(m.List()))
}

// ErrNoClient is the error for a name that no persistent client has.
const ErrNoClient errors.Error = "no persistent client with this name"

// ErrNotPaused is the error for a client that has no running pause.
const ErrNotPaused errors.Error = "this client is not paused"
