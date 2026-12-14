package lookup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// boktyvenBaseURL is a var (not a const) so tests can point it at an
// httptest.Server.
var boktyvenBaseURL = "https://boktyven.no/api/v1/books/search"

// BoktyvenProvider resolves ISBNs against Boktyven's documented book API
// (boktyven.no/api, OpenAPI at boktyven.no/api/openapi.json). It needs an
// access token, sent as X-Access-Token, and has a per-token quota (429 with
// Retry-After when used up); the Redis cache in front keeps us well under
// it. The API is for non-commercial hobby projects.
type BoktyvenProvider struct {
	token  string
	client *http.Client
}

// NewBoktyvenProvider builds a BoktyvenProvider. token must not be empty:
// the API answers 401 without one, so callers should leave the provider out
// instead (see main.go).
func NewBoktyvenProvider(token string) *BoktyvenProvider {
	return &BoktyvenProvider{token: token, client: &http.Client{Timeout: 5 * time.Second}}
}

func (p *BoktyvenProvider) Name() string { return "boktyven" }

type boktyvenBook struct {
	ISBN            string `json:"isbn"`
	Title           string `json:"title"`
	Author          string `json:"author"`
	Publisher       string `json:"publisher"`
	PublicationYear int    `json:"publicationYear"`
	Language        string `json:"language"`
	CoverURL        string `json:"coverUrl"`
}

type boktyvenResponse struct {
	Results []boktyvenBook `json:"results"`
}

func (p *BoktyvenProvider) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	q := url.Values{"q": {isbn}}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, boktyvenBaseURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("lookup: build boktyven request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Access-Token", p.token)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: boktyven request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lookup: boktyven returned status %d", resp.StatusCode)
	}

	var parsed boktyvenResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("lookup: decode boktyven response: %w", err)
	}

	// q matches ISBN, title or author: only trust the result whose own
	// ISBN is the one we asked for.
	var hit *boktyvenBook
	for i := range parsed.Results {
		if strings.ReplaceAll(parsed.Results[i].ISBN, "-", "") == isbn {
			hit = &parsed.Results[i]
			break
		}
	}
	if hit == nil || hit.Title == "" {
		return nil, ErrNotFound
	}

	return &book.Book{
		ISBN:      isbn,
		Title:     hit.Title,
		Author:    hit.Author,
		Publisher: hit.Publisher,
		Year:      hit.PublicationYear,
		CoverURL:  hit.CoverURL,
		Language:  hit.Language,
	}, nil
}

var _ Provider = (*BoktyvenProvider)(nil)
