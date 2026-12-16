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
	// ShelfID is the physical shelf the book stands on, or "" when it
	// hasn't been placed on one.
	ShelfID string
	Book    book.Book
}

// ShelfView is one physical shelf with the books standing on it, ordered
// left to right.
type ShelfView struct {
	ID       string
	Name     string
	Position int
	Items    []Item
}

// Board is everything the shelves page shows: the user's shelves, top to
// bottom, plus the books they own that aren't on any shelf yet.
type Board struct {
	Shelves []ShelfView
	// Unplaced holds the owned-but-not-placed books, newest added first.
	Unplaced []Item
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

// StatusAny is ListOptions.Status' "no reading-status filter" value — every
// book, whether or not it has been read. The values that do filter are
// library.StatusUnread/StatusReading/StatusRead.
const StatusAny = ""

// DefaultPerPage is the page size List uses when PerPage is 0.
const DefaultPerPage = 24

// ListOptions control List.
//
// Q fuzzily matches title, author and publisher together (internal/fuzzy).
// Field is a separate, display-only filter that hides books with nothing
// set in that field — it never changes what Q matches against. Status keeps
// only the books in that reading status (StatusAny for all of them).
// PerPage 0 means DefaultPerPage; a negative PerPage returns every match in
// one page (used by CSV export).
type ListOptions struct {
	Q      string
	Field  string
	Status string
	Sort   string
	Page   int
	// PerPage 0 means DefaultPerPage; negative means every match.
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
	MaxShelfName   = 60
	MaxCategoryLen = 100
)

// MaxCategories caps how many subject labels one book carries. The shared
// books row is written from form input on the save path, so this bounds
// what one user can put there for everyone.
const MaxCategories = 12

// MaxShelves caps how many shelves one user can create. It only exists to
// stop a runaway client from filling the table; no real home has this many.
const MaxShelves = 200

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

	// Shelf (the physical kind) errors.
	ErrShelfNameRequired = errors.New("shelf: shelf name is required")
	ErrShelfNameTooLong  = errors.New("shelf: shelf name too long")
	ErrDuplicateShelf    = errors.New("shelf: a shelf with that name already exists")
	ErrTooManyShelves    = errors.New("shelf: too many shelves")
	// ErrNotOnShelf means the book isn't placed on any shelf, so there is
	// nothing to move it along.
	ErrNotOnShelf = errors.New("shelf: book is not on a shelf")
)

// Stats describes a user's whole library at a glance — the counts the front
// page's greeting (internal/quip) is built from. Every field covers the
// entire library, never just one page of it.
type Stats struct {
	Total   int
	Unread  int
	Reading int
	Read    int
	// Pages is the summed page count of the books that have one; books
	// without a known page count simply don't contribute.
	Pages int
	// Authors is the number of distinct authors, compared case-insensitively.
	Authors int
	// TopAuthor is the most-owned author and TopAuthorCount how many of
	// their books the user has. Ties go to the most recently added of them.
	TopAuthor      string
	TopAuthorCount int
	// OldestYear and NewestYear bound the known publication years, both 0
	// when no book has a year.
	OldestYear int
	NewestYear int
	// AddedToday counts entries added on the same calendar day as the now
	// passed to Snapshot; AddedThisWeek those from the seven days before it.
	AddedToday    int
	AddedThisWeek int
	// LastAdded is when the newest entry was added, in now's location. It
	// is the zero time for an empty library.
	LastAdded time.Time
	// NoCover counts books without a cover image.
	NoCover int
}

// Snapshot is the front page's view of a library: the newest entries plus
// statistics for the whole thing, gathered in one pass so the page costs a
// single trip to the database.
type Snapshot struct {
	Recent []Item
	Stats  Stats
}
