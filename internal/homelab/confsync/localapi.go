package confsync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// localAPI calls the HTTP API of this server inside the process.
type localAPI struct {
	handler http.Handler
}

// newLocalAPI returns an API caller for h.  h must be the handler with the
// routes of the API without the authentication, and must not be nil.
func newLocalAPI(h http.Handler) (api *localAPI) {
	return &localAPI{handler: h}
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

// apiError is the error of an API call that the server refused.
type apiError struct {
	method string
	path   string
	body   string
	status int
}

// type check
var _ error = (*apiError)(nil)

// Error implements the error interface for *apiError.
func (err *apiError) Error() (msg string) {
	const maxBodyLen = 200

	body := err.body
	if len(body) > maxBodyLen {
		body = body[:maxBodyLen] + "..."
	}

	return fmt.Sprintf("%s %s: status %d: %s", err.method, err.path, err.status, body)
}

// do calls the API and returns the body of the response.  body is sent as JSON
// unless it is nil.  A status other than 200 is an error of type *apiError.
func (api *localAPI) do(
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
		return nil, &apiError{
			method: method,
			path:   path,
			body:   rec.body.String(),
			status: rec.status,
		}
	}

	return rec.body.Bytes(), nil
}

// ready returns true when the first-run setup of this server is done and its
// API answers.
func (api *localAPI) ready(ctx context.Context) (ok bool) {
	_, err := api.do(ctx, http.MethodGet, "/control/status", nil)

	return err == nil
}
