package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// cappelenDammBaseURL is a var (not a const) so tests can point it at an
// httptest.Server. cappelendamm.no (where tanum.no now redirects) renders
// its search on the server, but its search box queries this Meilisearch
// instance directly from the browser, with a public search-only key.
var cappelenDammBaseURL = "https://ms-52c55341a430-9557.fra.meilisearch.io"

// cappelenDammSearchKey is the public Meilisearch key embedded in
// cappelendamm.no's front-end JavaScript. If lookups start failing with
// 401/403, the site has probably rotated it: search the site's
// /_next/static chunks for "meilisearch.io" to find the new one.
const cappelenDammSearchKey = "105a6e0ce75eb58ad04b0f8966c9d2a21af90d37a25d2fbf22241b0e0fb183ef"

// cappelenDammIndex is the index the site's search box queries.
const cappelenDammIndex = "items"

// CappelenDammProvider resolves ISBNs against Cappelen Damm's web shop
// catalog. It only knows the publisher's own titles (and those of the
// shops it runs), so it's tried last, per CLAUDE.md's provider priority
// order.
type CappelenDammProvider struct {
	client *http.Client
}

// NewCappelenDammProvider builds a CappelenDammProvider.
func NewCappelenDammProvider() *CappelenDammProvider {
	return &CappelenDammProvider{client: &http.Client{Timeout: 5 * time.Second}}
}

func (p *CappelenDammProvider) Name() string { return "cappelen_damm" }

type cappelenDammHit struct {
	SKU      string `json:"sku"`
	Name     string `json:"name"`
	ItemType string `json:"itemType"`
	Images   []struct {
		URL string `json:"url"`
	} `json:"images"`
	ItemDetails struct {
		Title   string `json:"title"`
		Authors []struct {
			Name string `json:"name"`
		} `json:"authors"`
		Publisher       string `json:"publisher"`
		Language        string `json:"language"`
		PublicationDate string `json:"publicationDate"`
		NumberOfPages   int    `json:"numberOfPages"`
	} `json:"itemDetails"`
}

type cappelenDammResponse struct {
	Results []struct {
		Hits []cappelenDammHit `json:"hits"`
	} `json:"results"`
}

func (p *CappelenDammProvider) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	// The same multi-search request the site's search box sends, trimmed
	// to the fields we use (a full hit carries biographies, descriptions
	// and every image variant).
	body, err := json.Marshal(map[string]any{
		"queries": []map[string]any{{
			"indexUid": cappelenDammIndex,
			"q":        isbn,
			"limit":    5,
			"attributesToRetrieve": []string{
				"sku", "name", "itemType", "images.url",
				"itemDetails.title", "itemDetails.authors.name", "itemDetails.publisher",
				"itemDetails.language", "itemDetails.publicationDate", "itemDetails.numberOfPages",
			},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("lookup: encode cappelen damm request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(cappelenDammBaseURL, "/")+"/multi-search", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("lookup: build cappelen damm request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cappelenDammSearchKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: cappelen damm request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lookup: cappelen damm returned status %d", resp.StatusCode)
	}

	var parsed cappelenDammResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("lookup: decode cappelen damm response: %w", err)
	}

	// The search is fuzzy (an ISBN query also returns near-identical
	// ISBNs), so only trust a book whose SKU is exactly ours.
	var hit *cappelenDammHit
	for _, r := range parsed.Results {
		for i := range r.Hits {
			if r.Hits[i].SKU == isbn && r.Hits[i].ItemType == "book" {
				hit = &r.Hits[i]
				break
			}
		}
	}
	if hit == nil {
		return nil, ErrNotFound
	}

	title := hit.ItemDetails.Title
	if title == "" {
		title = hit.Name
	}
	if title == "" {
		return nil, ErrNotFound
	}

	authors := make([]string, 0, len(hit.ItemDetails.Authors))
	for _, a := range hit.ItemDetails.Authors {
		authors = append(authors, a.Name)
	}

	var cover string
	if len(hit.Images) > 0 {
		cover = hit.Images[0].URL
	}

	return &book.Book{
		ISBN:      isbn,
		Title:     title,
		Author:    strings.Join(authors, ", "),
		Publisher: hit.ItemDetails.Publisher,
		Year:      extractYear(hit.ItemDetails.PublicationDate),
		CoverURL:  cover,
		Language:  hit.ItemDetails.Language,
		Pages:     hit.ItemDetails.NumberOfPages,
	}, nil
}

var _ Provider = (*CappelenDammProvider)(nil)
