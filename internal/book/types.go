// Package book contains the shared domain types and interfaces for books.
// It has no dependency on any concrete storage or transport implementation.
package book

import "time"

// Book is the shared domain representation of a book.
//
// ID and CreatedAt are database-assigned and meaningless before a Book has
// been persisted, so they're excluded from JSON — the internal/lookup
// package marshals a Book as-is when caching a resolved-but-not-yet-saved
// result.
type Book struct {
	ID        string `json:"-"`
	ISBN      string `json:"isbn"`
	Title     string `json:"title"`
	Author    string `json:"author"`
	Publisher string `json:"publisher,omitempty"`
	Year      int    `json:"year,omitempty"`
	CoverURL  string `json:"cover_url,omitempty"`
	Language  string `json:"language,omitempty"`
	Pages     int    `json:"pages,omitempty"`
	// Format is the binding, as one of the canonical values in format.go
	// ("pocket", "innbundet", ...), or "" when no provider told us. It is
	// what makes a drawn shelf vary in height, so it matters well beyond
	// being a label.
	Format string `json:"format,omitempty"`
	// BackCoverURL is the back of the jacket, where a provider has one.
	// Most book covers are one continuous print wrapping front, spine and
	// back, so having both ends is what will let us work out the spine
	// colour later.
	BackCoverURL string `json:"back_cover_url,omitempty"`
	// Categories are the subject/genre labels the provider filed the book
	// under, broadest first where the provider orders them. Kept as the
	// provider's own words rather than mapped to a genre of our own: the
	// mapping belongs wherever shelves get arranged, not in the lookup.
	Categories []string `json:"categories,omitempty"`
	Source     string   `json:"source"`
	// Sources says which lookup provider each non-empty field came from,
	// keyed by the field's JSON name ("title", "cover_url", ...). Only set
	// on lookup results, where fields can be merged from several providers;
	// it isn't stored in the database.
	Sources   map[string]string `json:"sources,omitempty"`
	CreatedAt time.Time         `json:"-"`
}
