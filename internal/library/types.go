// Package library contains the shared domain types and interfaces for a
// user's library entries (the association between a user and a book they
// own/have read). It has no dependency on any concrete storage or transport
// implementation.
package library

import "time"

// Reading statuses an Entry can be in. These mirror the check constraint on
// library_entries.status (migration 000008).
const (
	StatusUnread  = "unread"
	StatusReading = "reading"
	StatusRead    = "read"
)

// ValidStatus reports whether s is one of the known reading statuses.
func ValidStatus(s string) bool {
	switch s {
	case StatusUnread, StatusReading, StatusRead:
		return true
	}
	return false
}

// Entry is the shared domain representation of a book in a user's library.
// An empty Status is treated as StatusUnread by the repositories.
//
// ShelfID is the physical shelf the book has been placed on, or "" when the
// user owns it but hasn't placed it anywhere; SortIndex is its position on
// that shelf, left to right, and is meaningless while ShelfID is empty.
// Location is the older free-text "plassering" note and is independent of
// both — placing a book on a shelf never rewrites it.
type Entry struct {
	ID        string
	UserID    string
	BookID    string
	AddedAt   time.Time
	Status    string
	Notes     string
	Location  string
	ShelfID   string
	SortIndex int
}

// Shelf is one physical shelf in a user's home: a named, ordered row of
// books. It deliberately carries no width or height — a shelf is full when
// the user says it is, so there is nothing to measure (decided with the
// user 2026-12-15). Position orders a user's shelves relative to each
// other, top to bottom.
type Shelf struct {
	ID        string
	UserID    string
	Name      string
	Position  int
	CreatedAt time.Time
}
