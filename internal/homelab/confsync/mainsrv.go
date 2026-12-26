package confsync

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// Timeouts of the HTTP server of the main server.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 1 * time.Minute
)

// bearerPrefix is the prefix of the value of the header Authorization.
const bearerPrefix = "Bearer "

// MainServer is the HTTP server of the main server.  It serves the bundle to
// the followers.
type MainServer struct {
	logger   *slog.Logger
	api      *localapi.API
	status   *status
	srv      *http.Server
	ln       net.Listener
	done     chan struct{}
	version  string
	sections []section

	// tokenHash is the SHA-256 hash of the token.
	tokenHash [sha256.Size]byte
}

// StartMain listens on conf.Addr and serves the bundle at [BundlePath] in a new
// goroutine.  No argument may be nil.
func StartMain(
	ctx context.Context,
	l *slog.Logger,
	conf *Config,
	api *localapi.API,
	st *status,
) (s *MainServer, err error) {
	lc := &net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", conf.Addr)
	if err != nil {
		return nil, fmt.Errorf("listening on %q: %w", conf.Addr, err)
	}

	s = &MainServer{
		logger:    l,
		api:       api,
		status:    st,
		ln:        ln,
		done:      make(chan struct{}),
		version:   conf.Version,
		sections:  allSections(),
		tokenHash: sha256.Sum256([]byte(conf.Token)),
	}

	mux := http.NewServeMux()
	mux.Handle(BundlePath, s)

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(l.Handler(), slog.LevelDebug),
	}

	go s.serve(ctx)

	return s, nil
}

// serve serves until the server is shut down.  It is intended to be used as a
// goroutine.
func (s *MainServer) serve(ctx context.Context) {
	defer close(s.done)
	defer slogutil.RecoverAndLog(ctx, s.logger)

	err := s.srv.Serve(s.ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.logger.ErrorContext(ctx, "serving the bundle", slogutil.KeyError, err)
	}
}

// Addr returns the address that the server listens on.
func (s *MainServer) Addr() (addr net.Addr) {
	return s.ln.Addr()
}

// Shutdown stops the server.  It waits for the requests that are in progress
// until ctx is done.  When it returns without an error, the port is closed.
func (s *MainServer) Shutdown(ctx context.Context) (err error) {
	err = s.srv.Shutdown(ctx)

	closeErr := s.ln.Close()
	if closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
		err = errors.Join(err, fmt.Errorf("closing listener: %w", closeErr))
	}

	select {
	case <-s.done:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}

// authorized returns true if r has the token.
func (s *MainServer) authorized(r *http.Request) (ok bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !ok {
		return false
	}

	// Compare hashes, so that the time of the comparison does not depend on
	// the length of the token.
	got := sha256.Sum256([]byte(token))

	return subtle.ConstantTimeCompare(got[:], s.tokenHash[:]) == 1
}

// type check
var _ http.Handler = (*MainServer)(nil)

// ServeHTTP implements the [http.Handler] interface for *MainServer.  It
// serves the bundle.
func (s *MainServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if !s.authorized(r) {
		s.status.addRequest(requestRefused)
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)

		return
	}

	if r.Method != http.MethodGet {
		s.status.addRequest(requestRefused)
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)

		return
	}

	b, etag, err := s.bundle(ctx)
	if err != nil {
		s.status.addRequest(requestFailed)
		s.logger.WarnContext(ctx, "building the bundle", slogutil.KeyError, err)
		http.Error(w, "the bundle is not available", http.StatusServiceUnavailable)

		return
	}

	w.Header().Set("ETag", etag)

	if r.Header.Get("If-None-Match") == etag {
		s.status.addRequest(requestNotChanged)
		w.WriteHeader(http.StatusNotModified)

		return
	}

	s.status.addRequest(requestSent)
	w.Header().Set("Content-Type", "application/json")

	// The error can only be a failure to write to the client.
	_ = json.NewEncoder(w).Encode(b)
}

// bundle returns the bundle of this server and its entity tag.
func (s *MainServer) bundle(ctx context.Context) (b *Bundle, etag string, err error) {
	if !s.api.Ready(ctx) {
		return nil, "", errors.Error("the first-run setup of this server is not done")
	}

	b, err = buildBundle(ctx, s.api, s.sections, s.version)
	if err != nil {
		return nil, "", err
	}

	hash, err := b.fingerprint()
	if err != nil {
		return nil, "", err
	}

	return b, `"` + hash + `"`, nil
}
