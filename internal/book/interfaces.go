package book

import (
	"context"
	"errors"
)

// ErrNotFound is returned when a book lookup finds no matching row.
var ErrNotFound = errors.New("book: not found")

// ErrDuplicateISBN is returned when creating a book whose ISBN already
// exists.
var ErrDuplicateISBN = errors.New("book: duplicate isbn")

// Repository defines persistence operations for Book. Implementations are
// expected to live outside this package (e.g. backed by a SQL database).
type Repository interface {
	Create(ctx context.Context, b *Book) error
	GetByID(ctx context.Context, id string) (*Book, error)
	// GetByIDs resolves many books in one go, keyed by id. It is the
	// batched form of GetByID, and exists because a user's library is a
	// list of entries pointing at shared book rows: resolving them one by
	// one is a round trip per book, which is the difference between one
	// query and several hundred on every page that shows books. Ids that
	// name no row are simply absent from the map — a missing book is not
	// an error here, since the caller is rendering a list and skips it.
	GetByIDs(ctx context.Context, ids []string) (map[string]*Book, error)
	GetByISBN(ctx context.Context, isbn string) (*Book, error)
	List(ctx context.Context) ([]*Book, error)
	Search(ctx context.Context, query string) ([]*Book, error)
	Update(ctx context.Context, b *Book) error
	// Swap replaces the metadata of the row old.ID with next's, but only if
	// the row still holds exactly old's metadata (compare-and-swap). It
	// reports whether it swapped; false means someone changed the row in
	// between, and the caller should re-read and retry.
	Swap(ctx context.Context, old, next *Book) (bool, error)
	Delete(ctx context.Context, id string) error
}

// Service defines the business-logic operations for books, built on top of
// a Repository. Implementations are expected to live outside this package.
type Service interface {
	Create(ctx context.Context, b *Book) (*Book, error)
	Get(ctx context.Context, id string) (*Book, error)
	List(ctx context.Context) ([]*Book, error)
	Update(ctx context.Context, b *Book) (*Book, error)
	Delete(ctx context.Context, id string) error
}
