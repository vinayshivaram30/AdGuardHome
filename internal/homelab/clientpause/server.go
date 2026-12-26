package clientpause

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

	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// Paths of the control calls.
const (
	// PathClientPause is the pattern of the path to start and to end the pause
	// of one client.
	PathClientPause = "/control/v1/clients/{name}/pause"

	// PathPauses is the path of the list of the running pauses.
	PathPauses = "/control/v1/pauses"
)

// Limits of the HTTP server.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 60 * time.Second

	// maxBodyLen is the maximum length of the body of a request in bytes.
	maxBodyLen = 1024
)

// bearerPrefix is the prefix of the value of the header Authorization.
const bearerPrefix = "Bearer "

// Server is the HTTP server for the control calls.
type Server struct {
	logger  *slog.Logger
	manager *Manager
	srv     *http.Server
	ln      net.Listener

	// done is closed when the server has stopped to serve.
	done chan struct{}

	// tokenHash is the hash of the token.
	tokenHash [sha256.Size]byte
}

// StartServer starts to listen on the address of conf and to serve the control
// calls.  l, conf, and m must not be nil.
func StartServer(ctx context.Context, l *slog.Logger, conf *Config, m *Manager) (s *Server, err error) {
	lc := &net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", conf.Addr)
	if err != nil {
		return nil, fmt.Errorf("listening on %q: %w", conf.Addr, err)
	}

	s = &Server{
		logger:    l,
		manager:   m,
		ln:        ln,
		done:      make(chan struct{}),
		tokenHash: sha256.Sum256([]byte(conf.Token)),
	}

	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+PathClientPause, s.handlePause)
	mux.HandleFunc(http.MethodDelete+" "+PathClientPause, s.handleResume)
	mux.HandleFunc(http.MethodGet+" "+PathPauses, s.handleList)

	s.srv = &http.Server{
		Handler:           s.withAuth(mux),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(l.Handler(), slog.LevelDebug),
	}

	go s.serve(ctx)

	return s, nil
}

// Addr returns the address on which s listens.
func (s *Server) Addr() (addr net.Addr) {
	return s.ln.Addr()
}

// serve serves until the server is shut down.  It is intended to be used as a
// goroutine.
func (s *Server) serve(ctx context.Context) {
	defer close(s.done)
	defer slogutil.RecoverAndLog(ctx, s.logger)

	err := s.srv.Serve(s.ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.logger.ErrorContext(ctx, "serving control calls", slogutil.KeyError, err)
	}
}

// Shutdown stops the server and waits until it has stopped to serve.
func (s *Server) Shutdown(ctx context.Context) (err error) {
	err = s.srv.Shutdown(ctx)

	// A shutdown that comes before the start of the serving does not close
	// the listener.
	closeErr := s.ln.Close()
	if errors.Is(closeErr, net.ErrClosed) {
		closeErr = nil
	}

	select {
	case <-s.done:
	case <-ctx.Done():
		err = errors.WithDeferred(err, ctx.Err())
	}

	return errors.WithDeferred(err, closeErr)
}

// withAuth returns a handler that calls h only for a request with the token.
func (s *Server) withAuth(h http.Handler) (wrapped http.Handler) {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "a valid token is required")

			return
		}

		h.ServeHTTP(w, r)
	})
}

// authorized returns true if r has the token.
func (s *Server) authorized(r *http.Request) (ok bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !ok {
		return false
	}

	// Compare hashes, so that the time of the comparison does not depend on
	// the length of the token.
	got := sha256.Sum256([]byte(token))

	return subtle.ConstantTimeCompare(got[:], s.tokenHash[:]) == 1
}

// writeJSON writes v as the response with the status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	// An error here means that the client has gone away.
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes an error response.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeManagerError writes the response for an error of the manager.
func (s *Server) writeManagerError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNoClient), errors.Is(err, ErrNotPaused):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		// The cause is on this server or in its settings, not in the request.
		// Do not send it to the caller: it can have addresses of clients.
		s.logger.ErrorContext(r.Context(), "control call", "path", r.URL.Path, slogutil.KeyError, err)
		writeError(w, http.StatusBadGateway, "the server could not change the client; see its log")
	}
}

// handlePause is the handler for POST [PathClientPause].
func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	req := struct {
		Minutes int `json:"minutes"`
	}{}

	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyLen)).Decode(&req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "the body must be JSON like {\"minutes\": 10}")

		return
	}

	if req.Minutes < MinMinutes || req.Minutes > MaxMinutes {
		msg := fmt.Sprintf("minutes must be from %d to %d", MinMinutes, MaxMinutes)
		writeError(w, http.StatusBadRequest, msg)

		return
	}

	name := r.PathValue("name")
	info, err := s.manager.Pause(r.Context(), name, time.Duration(req.Minutes)*time.Minute)
	if err != nil {
		s.writeManagerError(w, r, err)

		return
	}

	s.logger.InfoContext(r.Context(), "pause started", "client", name, "until", info.Until)
	writeJSON(w, http.StatusOK, info)
}

// handleResume is the handler for DELETE [PathClientPause].
func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	err := s.manager.Resume(r.Context(), name)
	if err != nil {
		s.writeManagerError(w, r, err)

		return
	}

	s.logger.InfoContext(r.Context(), "pause ended by a call", "client", name)
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "paused": false})
}

// handleList is the handler for GET [PathPauses].
func (s *Server) handleList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"pauses": s.manager.List()})
}
