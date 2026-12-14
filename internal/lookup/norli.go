package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// norliBaseURL is a var (not a const) so tests can point it at an
// httptest.Server.
var norliBaseURL = "https://www.norli.no/graphql"

// norliQuery asks Norli's storefront GraphQL API (Magento, the same endpoint
// norli.no's own pages use) for the product whose SKU is the ISBN. Book
// SKUs at Norli are the bare ISBN-13, so this is an exact filter rather than
// a fuzzy search. There's no public documentation for this API; the field
// names were read off the live schema.
const norliQuery = `query ($isbn: String!) {
  products(filter: { sku: { eq: $isbn } }) {
    items {
      sku
      name
      authors { name }
      editionreleaseyear_value
      language_value
      image { url }
      convert_product_page_attributes { code value }
    }
  }
}`

// NorliProvider resolves ISBNs against Norli's (the Norwegian bookstore
// chain) storefront catalog. It's tried last, per CLAUDE.md's provider
// priority order.
type NorliProvider struct {
	client *http.Client
}

// NewNorliProvider builds a NorliProvider.
func NewNorliProvider() *NorliProvider {
	return &NorliProvider{client: &http.Client{Timeout: 5 * time.Second}}
}

func (p *NorliProvider) Name() string { return "norli" }

type norliProduct struct {
	SKU     string `json:"sku"`
	Name    string `json:"name"`
	Authors []struct {
		Name string `json:"name"`
	} `json:"authors"`
	ReleaseYear string `json:"editionreleaseyear_value"`
	Language    string `json:"language_value"`
	Image       *struct {
		URL string `json:"url"`
	} `json:"image"`
	Attributes []struct {
		Code  string `json:"code"`
		Value string `json:"value"`
	} `json:"convert_product_page_attributes"`
}

type norliResponse struct {
	Data struct {
		Products struct {
			Items []norliProduct `json:"items"`
		} `json:"products"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (p *NorliProvider) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	body, err := json.Marshal(map[string]any{
		"query":     norliQuery,
		"variables": map[string]string{"isbn": isbn},
	})
	if err != nil {
		return nil, fmt.Errorf("lookup: encode norli request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, norliBaseURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("lookup: build norli request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: norli request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lookup: norli returned status %d", resp.StatusCode)
	}

	var parsed norliResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("lookup: decode norli response: %w", err)
	}
	if len(parsed.Errors) > 0 {
		return nil, fmt.Errorf("lookup: norli graphql error: %s", parsed.Errors[0].Message)
	}

	// The SKU filter is exact, but double-check rather than trust it blindly.
	var product *norliProduct
	for i := range parsed.Data.Products.Items {
		if parsed.Data.Products.Items[i].SKU == isbn {
			product = &parsed.Data.Products.Items[i]
			break
		}
	}
	if product == nil || product.Name == "" {
		return nil, ErrNotFound
	}

	authors := make([]string, 0, len(product.Authors))
	for _, a := range product.Authors {
		if name := strings.TrimSpace(a.Name); name != "" {
			authors = append(authors, name)
		}
	}

	attrs := make(map[string]string, len(product.Attributes))
	for _, a := range product.Attributes {
		attrs[a.Code] = strings.TrimSpace(a.Value)
	}

	year := yearFromString(product.ReleaseYear)
	if year == 0 {
		year = yearFromString(attrs["editionreleaseyear"])
	}
	language := product.Language
	if language == "" {
		language = attrs["language"]
	}
	pages, _ := strconv.Atoi(attrs["number_of_pages"])

	var cover string
	// Magento serves a generic placeholder for products without a picture;
	// no cover is better than that.
	if product.Image != nil && !strings.Contains(product.Image.URL, "placeholder") {
		cover = product.Image.URL
	}

	return &book.Book{
		ISBN:      isbn,
		Title:     product.Name,
		Author:    strings.Join(authors, ", "),
		Publisher: attrs["publisher_name"],
		Year:      year,
		CoverURL:  cover,
		Language:  language,
		Pages:     pages,
	}, nil
}

var _ Provider = (*NorliProvider)(nil)
