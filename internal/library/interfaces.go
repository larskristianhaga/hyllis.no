package library

import (
	"context"
	"errors"
)

// ErrNotFound is returned when a library entry lookup finds no matching row.
var ErrNotFound = errors.New("library: not found")

// ErrDuplicateEntry is returned when creating an entry for a (user, book)
// pair that already exists in the user's library.
var ErrDuplicateEntry = errors.New("library: duplicate entry")

// ErrDuplicateShelf is returned when creating a shelf whose name the user
// already uses.
var ErrDuplicateShelf = errors.New("library: duplicate shelf")

// Repository defines persistence operations for Entry. Implementations are
// expected to live outside this package (e.g. backed by a SQL database).
type Repository interface {
	Create(ctx context.Context, e *Entry) error
	GetByID(ctx context.Context, id string) (*Entry, error)
	GetByUserAndBook(ctx context.Context, userID, bookID string) (*Entry, error)
	ListByUser(ctx context.Context, userID string) ([]*Entry, error)
	Update(ctx context.Context, e *Entry) error
	Delete(ctx context.Context, id string) error
	// Place puts userID's entries on shelfID in exactly the given order:
	// entryIDs[i] lands at SortIndex i. An empty shelfID takes them off
	// whatever shelf they were on. Entries that aren't userID's are left
	// alone, so a forged id can't move someone else's book. It either
	// applies the whole order or nothing.
	Place(ctx context.Context, userID, shelfID string, entryIDs []string) error
}

// ShelfRepository defines persistence operations for Shelf. Deleting a
// shelf must leave its books in the library, un-placed (the database does
// this with ON DELETE SET NULL; see migration 000015).
type ShelfRepository interface {
	Create(ctx context.Context, s *Shelf) error
	GetByID(ctx context.Context, id string) (*Shelf, error)
	ListByUser(ctx context.Context, userID string) ([]*Shelf, error)
	Update(ctx context.Context, s *Shelf) error
	Delete(ctx context.Context, id string) error
}
