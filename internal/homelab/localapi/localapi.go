// Package localapi calls the HTTP API of this server inside the process, without
// the network and without the sign-in.  The packages of the home-lab fork use
// it to read and to change the settings in the same way as the dashboard does.
package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// API calls the HTTP API of this server inside the process.
type API struct {
	handler http.Handler
}

// New returns an API caller for h.  h must be the handler with the
// routes of the API without the authentication, and must not be nil.
func New(h http.Handler) (api *API) {
	return &API{handler: h}
}

// responseRecorder is an [http.ResponseWriter] that keeps the response.
type responseRecorder struct {
	header http.Header
	body   *bytes.Buffer
	status int
}

// type check
var _ http.ResponseWriter = (*responseRecorder)(nil)

// Header implements the [http.ResponseWriter] interface for *responseRecorder.
func (rec *responseRecorder) Header() (h http.Header) {
	return rec.header
}

// Write implements the [http.ResponseWriter] interface for *responseRecorder.
func (rec *responseRecorder) Write(b []byte) (n int, err error) {
	if rec.status == 0 {
		rec.status = http.StatusOK
	}

	return rec.body.Write(b)
}

// WriteHeader implements the [http.ResponseWriter] interface for
// *responseRecorder.
func (rec *responseRecorder) WriteHeader(status int) {
	if rec.status == 0 {
		rec.status = status
	}
}

// Error is the error of an API call that the server refused.
type Error struct {
	method string
	path   string
	body   string
	status int
}

// type check
var _ error = (*Error)(nil)

// Status returns the HTTP status of the response of the server.
func (err *Error) Status() (status int) {
	return err.status
}

// Error implements the error interface for *Error.
func (err *Error) Error() (msg string) {
	const maxBodyLen = 200

	body := err.body
	if len(body) > maxBodyLen {
		body = body[:maxBodyLen] + "..."
	}

	return fmt.Sprintf("%s %s: status %d: %s", err.method, err.path, err.status, body)
}

// Do calls the API and returns the body of the response.  body is sent as JSON
// unless it is nil.  A status other than 200 is an error of type *Error.
func (api *API) Do(
	ctx context.Context,
	method string,
	path string,
	body any,
) (resp []byte, err error) {
	reqBody := &bytes.Buffer{}
	if body != nil {
		err = json.NewEncoder(reqBody).Encode(body)
		if err != nil {
			return nil, fmt.Errorf("%s %s: encoding request: %w", method, path, err)
		}
	}

	r, err := http.NewRequestWithContext(ctx, method, path, reqBody)
	if err != nil {
		return nil, fmt.Errorf("%s %s: creating request: %w", method, path, err)
	}

	// The handlers require the content type for a request with a body, and
	// some of them log the remote address.
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}

	r.RemoteAddr = "127.0.0.1:0"

	rec := &responseRecorder{
		header: http.Header{},
		body:   &bytes.Buffer{},
	}

	api.handler.ServeHTTP(rec, r)

	if rec.status == 0 {
		rec.status = http.StatusOK
	}

	if rec.status != http.StatusOK {
		return nil, &Error{
			method: method,
			path:   path,
			body:   rec.body.String(),
			status: rec.status,
		}
	}

	return rec.body.Bytes(), nil
}

// Ready returns true when the first-run setup of this server is done and its
// API answers.
func (api *API) Ready(ctx context.Context) (ok bool) {
	_, err := api.Do(ctx, http.MethodGet, "/control/status", nil)

	return err == nil
}
