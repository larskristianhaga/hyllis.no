// Package api is the wire contract between hyllis' two services: the ISBN
// lookup API (internal/apiserver, which owns Redis and the external
// providers) and the web app (internal/webapp, which owns the pages, the
// Supabase login flow and the user's bookshelf in Postgres). It holds the
// error format and a Client for calling the API. It depends only on the
// plain book domain package — never on storage or lookup code — so the web
// app can be built and run without Redis or provider credentials.
//
// Every /v1 endpoint is called on behalf of an end user and authenticated
// with that user's Supabase access token as "Authorization: Bearer <jwt>";
// the API verifies it itself against Supabase's JWKS, so it never has to
// trust the web app (or whichever other client) about who the user is.
package api

import "fmt"

// Error codes returned in Error.Code.
const (
	CodeUnauthorized = "unauthorized"
	CodeNotFound     = "not_found"
	CodeInvalidISBN  = "invalid_isbn"
	CodeInternal     = "internal"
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

// IsCode reports whether err is an *Error with the given code.
func IsCode(err error, code string) bool {
	e, ok := err.(*Error)
	return ok && e.Code == code
}
