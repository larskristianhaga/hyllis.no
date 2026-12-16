// Package api is the wire contract between hyllis' two services: the ISBN
// lookup API (internal/apiserver, which owns Redis and the external
// providers) and the web app (internal/webapp, which owns the pages, the
// Supabase login flow and the user's bookshelf in Postgres). It holds the
// error format and a Client for calling the API. It depends only on the
// plain book domain package — never on storage or lookup code — so the web
// app can be built and run without Redis or provider credentials.
//
// The API is public and needs no authentication.
package api

import "fmt"

// Error codes returned in Error.Code.
const (
	CodeNotFound    = "not_found"
	CodeInvalidISBN = "invalid_isbn"
	CodeInvalidURL  = "invalid_url"
	CodeInternal    = "internal"
)

// Error is the body of every non-2xx API response, and what Client methods
// return for one.
type Error struct {
	// Status is the HTTP status code; it isn't part of the JSON body.
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("api: %d %s: %s", e.Status, e.Code, e.Message)
}

// Image is a book cover the lookup API fetched on the browser's behalf
// (GET /v1/cover). It is part of the contract rather than the fetching
// code's own type so the web app can relay a cover without importing
// internal/cover, which owns Redis and the outbound HTTP.
type Image struct {
	// ContentType is the image media type, always one of the raster types
	// the API allows (never image/svg+xml, which can carry script).
	ContentType string
	Data        []byte
}

// IsCode reports whether err is an *Error with the given code.
func IsCode(err error, code string) bool {
	e, ok := err.(*Error)
	return ok && e.Code == code
}
