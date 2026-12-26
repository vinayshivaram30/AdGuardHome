package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// EnvAddr is the name of the environment variable with the address to listen
// on, for example "0.0.0.0:9617".  The metrics are off when it is empty.
const EnvAddr = "DNSHOME_METRICS_ADDR"

// Path is the path of the page with the metrics.
const Path = "/metrics"

// Timeouts of the HTTP server.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 10 * time.Second
	idleTimeout       = 1 * time.Minute
)

// Server is the HTTP server that serves the page with the metrics.
type Server struct {
	logger *slog.Logger
	srv    *http.Server
	ln     net.Listener

	// done is closed when the goroutine that serves has returned.
	done chan struct{}
}

// Start listens on addr and serves the metrics of c at [Path] in a new
// goroutine.  l and c must not be nil.
func Start(ctx context.Context, l *slog.Logger, addr string, c *Collector) (s *Server, err error) {
	lc := &net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listening on %q: %w", addr, err)
	}

	mux := http.NewServeMux()
	mux.Handle(Path, c)

	s = &Server{
		logger: l,
		srv: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			WriteTimeout:      writeTimeout,
			IdleTimeout:       idleTimeout,
			ErrorLog:          slog.NewLogLogger(l.Handler(), slog.LevelDebug),
		},
		ln:   ln,
		done: make(chan struct{}),
	}

	go s.serve(ctx)

	return s, nil
}

// serve serves until the server is shut down.  It is intended to be used as a
// goroutine.
func (s *Server) serve(ctx context.Context) {
	defer close(s.done)
	defer slogutil.RecoverAndLog(ctx, s.logger)

	err := s.srv.Serve(s.ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.logger.ErrorContext(ctx, "serving metrics", slogutil.KeyError, err)
	}
}

// Addr returns the address that the server listens on.
func (s *Server) Addr() (addr net.Addr) {
	return s.ln.Addr()
}

// Shutdown stops the server.  It waits for the requests that are in progress
// until ctx is done.  When it returns without an error, the port is closed.
func (s *Server) Shutdown(ctx context.Context) (err error) {
	err = s.srv.Shutdown(ctx)

	// The HTTP server only closes a listener that it already serves.  Close it
	// here as well, for a shutdown that comes before the goroutine has started
	// to serve.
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

// StartFromEnv starts the server for the collector of the process, see
// [Default], on the address from the environment variable [EnvAddr].  It
// returns nil if the variable is empty.  It also returns nil if the server
// cannot start: the error is logged and the DNS server continues without the
// metrics.  l must not be nil.
func StartFromEnv(ctx context.Context, l *slog.Logger) (s *Server) {
	addr := os.Getenv(EnvAddr)
	if addr == "" {
		l.DebugContext(ctx, "metrics are off", "env", EnvAddr)

		return nil
	}

	s, err := Start(ctx, l, addr, Default())
	if err != nil {
		l.ErrorContext(ctx, "starting metrics; continuing without them", slogutil.KeyError, err)

		return nil
	}

	l.InfoContext(ctx, "serving metrics", "addr", s.Addr(), "path", Path)

	return s
}
