package lookup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// arkBaseURL is a var (not a const) so tests can point it at an
// httptest.Server. ark.no itself sits behind Vercel's bot checkpoint, but
// its product search is served by Constructor.io, which the site's own
// browser JavaScript calls directly with a public, search-only key.
var arkBaseURL = "https://ac.cnstrc.com/search/"

// arkSearchKey is ARK Bokhandel's public Constructor.io key, as embedded in
// ark.no's front-end (cnstrc.com/js/cust/ark-bokhandel_*.js). It only
// allows searching their public catalog. If lookups start failing with 4xx,
// Ark has probably rotated it: look it up again in that script.
const arkSearchKey = "key_aYSffE9HrxUQD3Yz"

// ArkProvider resolves ISBNs against ARK Bokhandel's product search. It's
// tried last, per CLAUDE.md's provider priority order.
type ArkProvider struct {
	client *http.Client
}

// NewArkProvider builds an ArkProvider.
func NewArkProvider() *ArkProvider {
	return &ArkProvider{client: &http.Client{Timeout: 5 * time.Second}}
}

func (p *ArkProvider) Name() string { return "ark" }

type arkResult struct {
	Value string `json:"value"`
	Data  struct {
		ID        string   `json:"id"`
		Authors   []string `json:"authors"`
		Publisher string   `json:"publisher"`
		Languages []string `json:"languages"`
		ImageURL  string   `json:"image_url"`
		Type      string   `json:"type_of_product"`
		// Images holds every picture of the product. The file name says
		// which is which: "default-<hash>.jpg" is the front, and about
		// three products in five also have "backcover-<hash>.jpg". There
		// are no spine pictures.
		Images []string `json:"images"`
		// Formats is the binding, e.g. ["Pocket"] or ["Innbundet"]. It
		// also marks the products that aren't objects at all ("E-Bok
		// (EPUB), nedlastbar"), which normalize away to no format.
		Formats []string `json:"formats"`
		// Groups is Ark's category tree. Each entry carries a display name
		// and the path of the branch it sits on, so depth orders them from
		// broad to specific.
		Groups []arkGroup `json:"groups"`
	} `json:"data"`
}

type arkGroup struct {
	DisplayName string `json:"display_name"`
	Path        string `json:"path"`
}

type arkResponse struct {
	Response struct {
		Results []arkResult `json:"results"`
		Facets  []struct {
			Name    string `json:"name"`
			Options []struct {
				Value string `json:"value"`
			} `json:"options"`
		} `json:"facets"`
	} `json:"response"`
}

func (p *ArkProvider) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	q := url.Values{
		"key":                  {arkSearchKey},
		"num_results_per_page": {"5"},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(arkBaseURL, "/")+"/"+url.PathEscape(isbn)+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("lookup: build ark request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: ark request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lookup: ark returned status %d", resp.StatusCode)
	}

	var parsed arkResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("lookup: decode ark response: %w", err)
	}

	// The search is free text, not an exact filter: only trust a product
	// whose id (Ark uses the ISBN-13 as product id) is what we asked for.
	results := parsed.Response.Results
	var product *arkResult
	for i := range results {
		if results[i].Data.ID == isbn {
			product = &results[i]
			break
		}
	}
	if product == nil || product.Value == "" {
		return nil, ErrNotFound
	}

	var language string
	if len(product.Data.Languages) > 0 {
		language = product.Data.Languages[0]
	}

	// The result itself carries no year; the publish_year facet does, but
	// it aggregates over every result, so only use it when ours is the
	// only one.
	var year int
	if len(results) == 1 {
		for _, f := range parsed.Response.Facets {
			if f.Name == "publish_year" && len(f.Options) == 1 {
				year = yearFromString(f.Options[0].Value)
			}
		}
	}

	return &book.Book{
		ISBN:         isbn,
		Title:        product.Value,
		Author:       strings.Join(product.Data.Authors, ", "),
		Publisher:    product.Data.Publisher,
		Year:         year,
		CoverURL:     product.Data.ImageURL,
		BackCoverURL: arkBackCover(product.Data.Images),
		Language:     language,
		Format:       arkFormat(product.Data.Formats),
		Categories:   arkCategories(product.Data.Groups),
	}, nil
}

// arkFormat picks the first binding Ark lists that names a physical book.
func arkFormat(formats []string) string {
	for _, f := range formats {
		if normalized := book.NormalizeFormat(f); normalized != "" {
			return normalized
		}
	}
	return ""
}

// arkBackCover returns the back-cover picture, if the product has one.
func arkBackCover(images []string) string {
	for _, u := range images {
		if name := u[strings.LastIndexByte(u, '/')+1:]; strings.HasPrefix(name, "backcover") {
			return u
		}
	}
	return ""
}

// arkCategories flattens Ark's category tree into subject labels, broadest
// first. The root ("Bøker") says nothing and is dropped, duplicate names
// are collapsed, and names at the same depth are sorted so that the order
// doesn't depend on which order the search happened to return them in —
// it varies between identical calls.
func arkCategories(groups []arkGroup) []string {
	type entry struct {
		name  string
		depth int
	}
	entries := make([]entry, 0, len(groups))
	seen := make(map[string]bool, len(groups))
	for _, g := range groups {
		name := strings.TrimSpace(g.DisplayName)
		depth := strings.Count(strings.Trim(g.Path, "/"), "/") + 1
		if name == "" || depth <= 1 || seen[name] {
			continue
		}
		seen[name] = true
		entries = append(entries, entry{name: name, depth: depth})
	}
	if len(entries) == 0 {
		return nil
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if a.depth != b.depth {
			return a.depth - b.depth
		}
		return strings.Compare(a.name, b.name)
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.name)
	}
	return out
}

var _ Provider = (*ArkProvider)(nil)
