package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// Platekompaniet's catalog search is Algolia, which platekompaniet.no's own
// JavaScript calls directly. The Magento GraphQL API can't be used for the
// lookup itself (product SKUs are internal numbers, and the ISBN is neither
// filterable nor searchable there), but it does publish the Algolia app id,
// public search-only key and index name in storeConfig. We read those at
// first use instead of hard-coding them, and read them again if Algolia
// ever rejects the key.
//
// Both URLs are vars (not consts) so tests can point them at an
// httptest.Server.
var (
	platekompanietGraphQLURL = "https://www.platekompaniet.no/graphql"
	platekompanietSearchURL  = func(appID, index string) string {
		return "https://" + strings.ToLower(appID) + "-dsn.algolia.net/1/indexes/" + url.PathEscape(index) + "/query"
	}
)

const platekompanietConfigQuery = `{ storeConfig { algoliasearch_app_id algoliasearch_api_key algoliasearch_instantsearch { index_name } } }`

// errPlatekompanietKeyRejected marks an Algolia 401/403, after which the
// search config is fetched again.
var errPlatekompanietKeyRejected = errors.New("lookup: platekompaniet algolia key rejected")

type platekompanietConfig struct {
	AppID string
	Key   string
	Index string
}

// PlatekompanietProvider resolves ISBNs against Platekompaniet's product
// search. It's tried last, per CLAUDE.md's provider priority order.
type PlatekompanietProvider struct {
	client *http.Client

	mu     sync.Mutex
	config *platekompanietConfig
}

// NewPlatekompanietProvider builds a PlatekompanietProvider.
func NewPlatekompanietProvider() *PlatekompanietProvider {
	return &PlatekompanietProvider{client: &http.Client{Timeout: 5 * time.Second}}
}

func (p *PlatekompanietProvider) Name() string { return "platekompaniet" }

type platekompanietHit struct {
	Name          string          `json:"name"`
	ISBN          json.RawMessage `json:"isbn"`
	Author        []string        `json:"author"`
	BookLanguages string          `json:"book_languages"`
	ReleaseDate   string          `json:"release_date"`
	ImageURL      string          `json:"image_url"`
}

type platekompanietSearchResponse struct {
	Hits []platekompanietHit `json:"hits"`
}

func (p *PlatekompanietProvider) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	cfg, err := p.searchConfig(ctx, false)
	if err != nil {
		return nil, err
	}
	hits, err := p.search(ctx, cfg, isbn)
	if errors.Is(err, errPlatekompanietKeyRejected) {
		if cfg, err = p.searchConfig(ctx, true); err != nil {
			return nil, err
		}
		hits, err = p.search(ctx, cfg, isbn)
	}
	if err != nil {
		return nil, err
	}

	// The search is fuzzy: an unknown ISBN still returns the closest
	// product. Only trust a hit whose own ISBN is the one we asked for.
	var hit *platekompanietHit
	for i := range hits {
		if rawString(hits[i].ISBN) == isbn {
			hit = &hits[i]
			break
		}
	}
	if hit == nil || hit.Name == "" {
		return nil, ErrNotFound
	}

	// Algolia's copy has no publisher or page count.
	return &book.Book{
		ISBN:     isbn,
		Title:    hit.Name,
		Author:   strings.Join(hit.Author, ", "),
		Year:     extractYear(hit.ReleaseDate),
		CoverURL: hit.ImageURL,
		Language: hit.BookLanguages,
	}, nil
}

func (p *PlatekompanietProvider) search(ctx context.Context, cfg *platekompanietConfig, isbn string) ([]platekompanietHit, error) {
	body, err := json.Marshal(map[string]any{"query": isbn, "hitsPerPage": 5})
	if err != nil {
		return nil, fmt.Errorf("lookup: encode platekompaniet request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, platekompanietSearchURL(cfg.AppID, cfg.Index), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("lookup: build platekompaniet request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Algolia-Application-Id", cfg.AppID)
	req.Header.Set("X-Algolia-API-Key", cfg.Key)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: platekompaniet request: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errPlatekompanietKeyRejected
	default:
		return nil, fmt.Errorf("lookup: platekompaniet returned status %d", resp.StatusCode)
	}

	var parsed platekompanietSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("lookup: decode platekompaniet response: %w", err)
	}
	return parsed.Hits, nil
}

// searchConfig returns the cached Algolia config, fetching it from
// Platekompaniet's storeConfig on first use or when refresh is set.
func (p *PlatekompanietProvider) searchConfig(ctx context.Context, refresh bool) (*platekompanietConfig, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.config != nil && !refresh {
		return p.config, nil
	}

	body, err := json.Marshal(map[string]string{"query": platekompanietConfigQuery})
	if err != nil {
		return nil, fmt.Errorf("lookup: encode platekompaniet config request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, platekompanietGraphQLURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("lookup: build platekompaniet config request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: platekompaniet config request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lookup: platekompaniet config returned status %d", resp.StatusCode)
	}

	var parsed struct {
		Data struct {
			StoreConfig struct {
				AppID         string `json:"algoliasearch_app_id"`
				Key           string `json:"algoliasearch_api_key"`
				InstantSearch struct {
					IndexName string `json:"index_name"`
				} `json:"algoliasearch_instantsearch"`
			} `json:"storeConfig"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("lookup: decode platekompaniet config: %w", err)
	}
	sc := parsed.Data.StoreConfig
	if sc.AppID == "" || sc.Key == "" || sc.InstantSearch.IndexName == "" {
		return nil, errors.New("lookup: platekompaniet config is missing algolia settings")
	}

	p.config = &platekompanietConfig{AppID: sc.AppID, Key: sc.Key, Index: sc.InstantSearch.IndexName}
	return p.config, nil
}

// rawString reads a JSON value that may be a string or a bare number
// (Algolia's ISBN fields are not consistently typed) as plain text.
func rawString(v json.RawMessage) string {
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(v))
}

var _ Provider = (*PlatekompanietProvider)(nil)
