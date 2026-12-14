// Package shelf is the business logic for a user's own bookshelf: listing,
// searching, adding, importing, editing and removing the books they own,
// plus the local profile mirror. It runs inside the web app
// (internal/webapp), directly against the book/library/user repositories
// (Postgres in production, see internal/db).
//
// It never talks to external services: resolving an unknown ISBN is the
// lookup API's job (internal/apiserver), reached via internal/api.
//
// Every method takes the caller's user id, which must come from a verified
// Supabase access token (auth.Claims.UserID) — never from request input.
package shelf

import (
	"errors"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// Item is one book in a user's library: the user's library entry (id,
// added-at, reading status, notes, location) plus the shared book metadata
// it points at. ID is the library entry id, never the shared books.id.
type Item struct {
	ID       string
	AddedAt  time.Time
	Status   string
	Notes    string
	Location string
	Book     book.Book
}

// Profile is a user's local profile mirror.
type Profile struct {
	ID          string
	Email       string
	DisplayName string
}

// Library sort orders (ListOptions.Sort). SortNewest is the default.
const (
	SortNewest = "new"
	SortOldest = "old"
	SortTitle  = "title"
	SortAuthor = "author"
)

// Field filters (ListOptions.Field). FieldAll is the default.
const (
	FieldAll       = "all"
	FieldTitle     = "title"
	FieldAuthor    = "author"
	FieldPublisher = "publisher"
)

// DefaultPerPage is the page size List uses when PerPage is 0.
const DefaultPerPage = 24

// ListOptions control List.
//
// Q fuzzily matches title, author and publisher together (internal/fuzzy).
// Field is a separate, display-only filter that hides books with nothing
// set in that field — it never changes what Q matches against. PerPage 0
// means DefaultPerPage; a negative PerPage returns every match in one page
// (used by CSV export).
type ListOptions struct {
	Q       string
	Field   string
	Sort    string
	Page    int
	PerPage int
}

// Page is one page of List results.
type Page struct {
	Items []Item
	// Total is the user's whole, unfiltered library size.
	Total int
	// Matches is how many books matched Q/Field across all pages.
	Matches int
	// NextPage is the following page number, or 0 on the last page.
	NextPage int
}

// AddRequest is a book (from a lookup, the manual-entry form, or an
// import) to add to a user's library. Status, Notes and Location apply only
// if the entry is newly created.
type AddRequest struct {
	Book     book.Book
	Status   string
	Notes    string
	Location string
}

// AddResult is what Add returns. Existed is true when the user already had
// the book, in which case Item is their existing entry.
type AddResult struct {
	Item    Item
	Existed bool
}

// ImportResult counts what Import did.
type ImportResult struct {
	Added    int
	Existing int
	Skipped  int
}

// EntryUpdate is an edit of an entry's per-user fields.
type EntryUpdate struct {
	Status   string
	Notes    string
	Location string
}

// Limits on the free-text entry fields, in runes.
const (
	MaxNotesLen    = 2000
	MaxLocationLen = 200
)

// MaxImportItems caps how many items one Import takes.
const MaxImportItems = 5000

// Errors returned by Service. Validation errors are distinct so the web app
// can map each one to its own message.
var (
	// ErrNotFound means the entry (or profile) doesn't exist or isn't the
	// caller's — the two are deliberately indistinguishable.
	ErrNotFound        = errors.New("shelf: not found")
	ErrInvalidISBN     = errors.New("shelf: isbn must be 13 digits")
	ErrInvalidBook     = errors.New("shelf: title and author are required and source must be known")
	ErrInvalidStatus   = errors.New("shelf: status must be unread, reading or read")
	ErrNotesTooLong    = errors.New("shelf: notes too long")
	ErrLocationTooLong = errors.New("shelf: location too long")
	ErrTooManyItems    = errors.New("shelf: too many items")
)
