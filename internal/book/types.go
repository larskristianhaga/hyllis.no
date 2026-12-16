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
	// Having both ends of the print says what the book's colours are, but
	// not what its spine's colour is — the two agreeing only means the
	// cover is one continuous print, not that the spine joins in.
	BackCoverURL string `json:"back_cover_url,omitempty"`
	// Categories are the subject/genre labels the provider filed the book
	// under, broadest first where the provider orders them. Kept as the
	// provider's own words rather than mapped to a genre of our own: the
	// mapping belongs wherever shelves get arranged, not in the lookup.
	Categories []string `json:"categories,omitempty"`
	// CoverColors and BackCoverColors are the colours the front and back
	// pictures are mostly made of, most of the picture first, as
	// "#rrggbb" (see internal/palette). They are derived from the images
	// rather than reported by any provider.
	//
	// They are NOT the colour of the spine, and nothing may draw a spine
	// with them: a spine is very often white, black or the publisher's
	// own colour however loud the front is, and no provider has a picture
	// of one. They are a signal for arranging a shelf, not a fact about
	// how a book looks edge-on.
	CoverColors     []string `json:"cover_colors,omitempty"`
	BackCoverColors []string `json:"back_cover_colors,omitempty"`
	Source          string   `json:"source"`
	// Sources says which lookup provider each non-empty field came from,
	// keyed by the field's JSON name ("title", "cover_url", ...). Only set
	// on lookup results, where fields can be merged from several providers;
	// it isn't stored in the database.
	Sources   map[string]string `json:"sources,omitempty"`
	CreatedAt time.Time         `json:"-"`
}
