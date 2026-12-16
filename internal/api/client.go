package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// Client calls the hyllis lookup API, which is public and needs no token.
// Errors returned by the API come back as *Error.
type Client struct {
	baseURL string
	http    *http.Client
}

// NewClient builds a Client for the API at baseURL (e.g.
// "http://127.0.0.1:8081").
func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		// Lookups fan out to four external providers on a cache miss, so
		// leave generous headroom over their own timeouts.
		http: &http.Client{Timeout: 30 * time.Second},
	}
}

// Lookup resolves an ISBN via the API's cache → external providers chain
// (GET /v1/lookup/{isbn}). It saves nothing. It returns an *Error with
// CodeNotFound when every provider missed.
func (c *Client) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	var b book.Book
	return &b, c.do(ctx, http.MethodGet, "/v1/lookup/"+url.PathEscape(isbn), nil, &b)
}

// coverMaxBytes bounds a relayed cover, matching the API's own cap. A
// truthful Content-Length is not something to rely on, so the body is read
// through a limit either way.
const coverMaxBytes = 1 << 20

// Cover fetches a book cover through the API (GET /v1/cover), which gets
// it from the provider hosting it. It exists so the web app can serve
// covers from its own origin without ever connecting to a bookshop: the
// browser asks hyllis, hyllis asks the API, the API asks the provider.
//
// It returns an *Error with CodeNotFound when there is no image there, and
// with CodeInvalidURL when the URL is one the API refuses to fetch.
func (c *Client) Cover(ctx context.Context, rawURL string) (*Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/cover?url="+url.QueryEscape(rawURL), nil)
	if err != nil {
		return nil, fmt.Errorf("api: build request: %w", err)
	}
	req.Header.Set("Accept", "image/*")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("api: GET /v1/cover: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		apiErr := &Error{Status: resp.StatusCode}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(apiErr); err != nil || apiErr.Code == "" {
			apiErr.Code = CodeInternal
			apiErr.Message = http.StatusText(resp.StatusCode)
		}
		return nil, apiErr
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, coverMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("api: read cover: %w", err)
	}
	return &Image{ContentType: resp.Header.Get("Content-Type"), Data: data}, nil
}

// Warm sends an unauthenticated GET /health so a stopped API machine is
// started before the user's first lookup. Fly's proxy starts a stopped
// machine on any request, so the response itself does not matter. It
// returns an error only when the API could not be reached or did not
// answer 2xx.
func (c *Client) Warm(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/health", nil)
	if err != nil {
		return fmt.Errorf("api: build request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("api: GET /health: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("api: GET /health: status %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("api: encode request: %w", err)
		}
		rd = bytes.NewReader(buf)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return fmt.Errorf("api: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("api: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		apiErr := &Error{Status: resp.StatusCode}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(apiErr); err != nil || apiErr.Code == "" {
			apiErr.Code = CodeInternal
			apiErr.Message = http.StatusText(resp.StatusCode)
		}
		return apiErr
	}

	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("api: decode %s %s: %w", method, path, err)
	}
	return nil
}
