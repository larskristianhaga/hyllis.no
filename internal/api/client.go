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

// Client calls the hyllis lookup API. Every method takes the end user's
// Supabase access token and forwards it as a Bearer token. Errors returned
// by the API come back as *Error.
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
func (c *Client) Lookup(ctx context.Context, token, isbn string) (*book.Book, error) {
	var b book.Book
	return &b, c.do(ctx, token, http.MethodGet, "/v1/lookup/"+url.PathEscape(isbn), nil, &b)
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

func (c *Client) do(ctx context.Context, token, method, path string, body, out any) error {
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
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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
