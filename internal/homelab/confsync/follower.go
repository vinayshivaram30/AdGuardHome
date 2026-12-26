package confsync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/AdguardTeam/AdGuardHome/internal/homelab/localapi"
	"github.com/AdguardTeam/golibs/errors"
	"github.com/AdguardTeam/golibs/logutil/slogutil"
)

// Limits of the request for the bundle.
const (
	// fetchTimeout is the timeout of the whole request.
	fetchTimeout = 10 * time.Second

	// dialTimeout is the timeout of the connection to the main server.
	dialTimeout = 5 * time.Second

	// maxBundleSize is the maximum size of the bundle in bytes.
	maxBundleSize = 8 * 1024 * 1024
)

// startDelay is the time before the first round.  It gives the DNS server time
// to start.
const startDelay = 2 * time.Second

// follower fetches the bundle from the main server and applies it to this
// server.
type follower struct {
	logger   *slog.Logger
	api      *localapi.API
	status   *status
	client   *http.Client
	now      func() (t time.Time)
	bundle   *Bundle
	url      string
	token    string
	version  string
	etag     string
	lastLog  string
	sections []section
	interval time.Duration
}

// newFollower returns a follower.  No argument may be nil.
func newFollower(l *slog.Logger, conf *Config, api *localapi.API, st *status) (f *follower) {
	return &follower{
		logger:   l,
		api:      api,
		status:   st,
		client:   newFetchClient(),
		now:      time.Now,
		url:      conf.MainURL.String() + BundlePath,
		token:    conf.Token,
		version:  conf.Version,
		sections: allSections(),
		interval: conf.Interval,
	}
}

// newFetchClient returns the HTTP client for the requests to the main server.
func newFetchClient() (c *http.Client) {
	dialer := &net.Dialer{Timeout: dialTimeout}

	return &http.Client{
		Transport: &http.Transport{
			// Connect directly, never through a proxy from the environment:
			// the request carries the token.
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: dialTimeout,
			// There is one request per round, so a connection that is kept
			// open has no use.  It would also keep a slot on the main server.
			DisableKeepAlives: true,
		},
		Timeout: fetchTimeout,
		// Do not follow a redirect: the request carries the token.
		CheckRedirect: func(_ *http.Request, _ []*http.Request) (err error) {
			return http.ErrUseLastResponse
		},
	}
}

// run runs the rounds until ctx is done.  It is intended to be used as a
// goroutine.
func (f *follower) run(ctx context.Context) {
	defer slogutil.RecoverAndLog(ctx, f.logger)

	timer := time.NewTimer(startDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			f.round(ctx)
			timer.Reset(f.interval)
		}
	}
}

// round does one round and records its result.
func (f *follower) round(ctx context.Context) {
	res, err := f.sync(ctx)
	f.status.addRound(res, f.now())
	f.logResult(ctx, res, err)
}

// logResult logs the result of a round.  A result that repeats is only logged
// once, so that a main server that is off does not fill the log.
func (f *follower) logResult(ctx context.Context, res string, err error) {
	msg := res
	switch {
	case err != nil:
		msg = res + ": " + err.Error()
	case res == roundApplied:
		// A round that applied settings and a round without a change both end
		// in sync.
		f.logger.InfoContext(ctx, "applied settings from the main server")
		msg = roundUnchanged
	}

	if msg == f.lastLog {
		return
	}

	f.lastLog = msg

	switch res {
	case roundUnchanged, roundApplied:
		f.logger.InfoContext(ctx, "in sync with the main server")
	case roundNotReady:
		f.logger.InfoContext(ctx, "waiting for the first-run setup of this server")
	default:
		f.logger.WarnContext(ctx, "not in sync with the main server", "result", res, slogutil.KeyError, err)
	}
}

// sync fetches the bundle and applies the sections that differ.  It returns
// the result of the round.
func (f *follower) sync(ctx context.Context) (res string, err error) {
	if !f.api.Ready(ctx) {
		return roundNotReady, nil
	}

	b, err := f.fetch(ctx)
	if err != nil {
		return roundFailed, fmt.Errorf("fetching the bundle: %w", err)
	}

	err = b.validate(f.version, f.sections)
	if err != nil {
		var verErr *versionError
		if errors.As(err, &verErr) {
			return roundVersionDiffers, err
		}

		return roundFailed, fmt.Errorf("bad bundle: %w", err)
	}

	var errs []error
	applied := false
	for _, s := range f.sections {
		var changed bool
		changed, err = f.syncSection(ctx, s, b.Sections[s.name()])
		if err != nil {
			f.status.addSectionError(s.name())
			errs = append(errs, fmt.Errorf("section %q: %w", s.name(), err))
		}

		applied = applied || changed
	}

	switch {
	case len(errs) > 0:
		return roundFailed, errors.Join(errs...)
	case applied:
		return roundApplied, nil
	default:
		return roundUnchanged, nil
	}
}

// syncSection makes the section s of this server the same as want.  changed is
// true if the section was written.
func (f *follower) syncSection(
	ctx context.Context,
	s section,
	want json.RawMessage,
) (changed bool, err error) {
	have, err := s.read(ctx, f.api)
	if err != nil {
		return false, fmt.Errorf("reading: %w", err)
	}

	same, err := sectionSame(s, want, have)
	if err != nil {
		return false, err
	}

	if same {
		return false, nil
	}

	err = s.apply(ctx, f.api, want, have)
	if err != nil {
		return false, fmt.Errorf("applying: %w", err)
	}

	// Read again: the server must now have what the main server has.
	have, err = s.read(ctx, f.api)
	if err != nil {
		return true, fmt.Errorf("reading after applying: %w", err)
	}

	same, err = sectionSame(s, want, have)
	if err != nil {
		return true, err
	}

	if !same {
		return true, errors.Error("the settings still differ after applying")
	}

	return true, nil
}

// fetch returns the bundle of the main server.  When the main server says that
// the bundle has not changed, fetch returns the bundle of the last call.
func (f *follower) fetch(ctx context.Context) (b *Bundle, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", bearerPrefix+f.token)
	if f.bundle != nil && f.etag != "" {
		req.Header.Set("If-None-Match", f.etag)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.WithDeferred(err, resp.Body.Close()) }()

	switch resp.StatusCode {
	case http.StatusOK:
		b, err = readBundle(resp.Body)
		if err != nil {
			return nil, err
		}

		f.bundle, f.etag = b, resp.Header.Get("ETag")

		return b, nil
	case http.StatusNotModified:
		if f.bundle == nil {
			return nil, errors.Error("main server sent status 304 without a request for it")
		}

		return f.bundle, nil
	default:
		return nil, fmt.Errorf("main server sent status %d", resp.StatusCode)
	}
}

// readBundle reads a bundle from r.
func readBundle(r io.Reader) (b *Bundle, err error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBundleSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if len(data) > maxBundleSize {
		return nil, fmt.Errorf("bundle is larger than %d bytes", maxBundleSize)
	}

	b = &Bundle{}
	err = json.Unmarshal(data, b)
	if err != nil {
		return nil, fmt.Errorf("decoding bundle: %w", err)
	}

	return b, nil
}
