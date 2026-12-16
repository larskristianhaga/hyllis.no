package library

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

// MemoryRepository is an in-memory Repository implementation. It exists for
// local development without a database configured, mirroring
// book.MemoryRepository's fallback role.
type MemoryRepository struct {
	mu      sync.RWMutex
	entries map[string]*Entry
}

// NewMemoryRepository builds an empty MemoryRepository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{entries: make(map[string]*Entry)}
}

func (r *MemoryRepository) Create(_ context.Context, e *Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, existing := range r.entries {
		if existing.UserID == e.UserID && existing.BookID == e.BookID {
			return ErrDuplicateEntry
		}
	}

	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.AddedAt.IsZero() {
		e.AddedAt = time.Now()
	}
	if e.Status == "" {
		e.Status = StatusUnread
	}
	copied := *e
	r.entries[e.ID] = &copied
	return nil
}

func (r *MemoryRepository) GetByID(_ context.Context, id string) (*Entry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	e, ok := r.entries[id]
	if !ok {
		return nil, fmt.Errorf("%w: id %q", ErrNotFound, id)
	}
	copied := *e
	return &copied, nil
}

func (r *MemoryRepository) GetByUserAndBook(_ context.Context, userID, bookID string) (*Entry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, e := range r.entries {
		if e.UserID == userID && e.BookID == bookID {
			copied := *e
			return &copied, nil
		}
	}
	return nil, fmt.Errorf("%w: user %q book %q", ErrNotFound, userID, bookID)
}

func (r *MemoryRepository) ListByUser(_ context.Context, userID string) ([]*Entry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make([]*Entry, 0, len(r.entries))
	for _, e := range r.entries {
		if e.UserID == userID {
			copied := *e
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].AddedAt.Equal(out[j].AddedAt) {
			return out[i].AddedAt.After(out[j].AddedAt)
		}
		return out[i].BookID < out[j].BookID
	})
	return out, nil
}

func (r *MemoryRepository) Update(_ context.Context, e *Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.entries[e.ID]; !exists {
		return fmt.Errorf("%w: id %q", ErrNotFound, e.ID)
	}
	copied := *e
	r.entries[e.ID] = &copied
	return nil
}

func (r *MemoryRepository) Delete(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.entries[id]; !exists {
		return fmt.Errorf("%w: id %q", ErrNotFound, id)
	}
	delete(r.entries, id)
	return nil
}

// Place implements Repository.Place against the in-memory map. It ignores
// ids the user doesn't own, mirroring the SQL repository's user_id guard.
func (r *MemoryRepository) Place(_ context.Context, userID, shelfID string, entryIDs []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i, id := range entryIDs {
		e, ok := r.entries[id]
		if !ok || e.UserID != userID {
			continue
		}
		e.ShelfID, e.SortIndex = shelfID, i
	}
	return nil
}

var _ Repository = (*MemoryRepository)(nil)

// MemoryShelfRepository is an in-memory ShelfRepository, the shelf-side
// counterpart to MemoryRepository for local development without a
// database.
type MemoryShelfRepository struct {
	mu      sync.RWMutex
	shelves map[string]*Shelf
}

// NewMemoryShelfRepository builds an empty MemoryShelfRepository.
func NewMemoryShelfRepository() *MemoryShelfRepository {
	return &MemoryShelfRepository{shelves: make(map[string]*Shelf)}
}

func (r *MemoryShelfRepository) Create(_ context.Context, s *Shelf) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, existing := range r.shelves {
		if existing.UserID == s.UserID && existing.Name == s.Name {
			return ErrDuplicateShelf
		}
	}

	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now()
	}
	copied := *s
	r.shelves[s.ID] = &copied
	return nil
}

func (r *MemoryShelfRepository) GetByID(_ context.Context, id string) (*Shelf, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	s, ok := r.shelves[id]
	if !ok {
		return nil, fmt.Errorf("%w: shelf id %q", ErrNotFound, id)
	}
	copied := *s
	return &copied, nil
}

// ListByUser returns userID's shelves ordered by Position, with the
// creation time (then the id) breaking ties — Go's map iteration order is
// random, so an explicit sort is what makes the list stable.
func (r *MemoryShelfRepository) ListByUser(_ context.Context, userID string) ([]*Shelf, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make([]*Shelf, 0, len(r.shelves))
	for _, s := range r.shelves {
		if s.UserID == userID {
			copied := *s
			out = append(out, &copied)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		switch {
		case out[i].Position != out[j].Position:
			return out[i].Position < out[j].Position
		case !out[i].CreatedAt.Equal(out[j].CreatedAt):
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		default:
			return out[i].ID < out[j].ID
		}
	})
	return out, nil
}

func (r *MemoryShelfRepository) Update(_ context.Context, s *Shelf) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.shelves[s.ID]; !exists {
		return fmt.Errorf("%w: shelf id %q", ErrNotFound, s.ID)
	}
	for _, existing := range r.shelves {
		if existing.ID != s.ID && existing.UserID == s.UserID && existing.Name == s.Name {
			return ErrDuplicateShelf
		}
	}
	copied := *s
	r.shelves[s.ID] = &copied
	return nil
}

func (r *MemoryShelfRepository) Delete(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.shelves[id]; !exists {
		return fmt.Errorf("%w: shelf id %q", ErrNotFound, id)
	}
	delete(r.shelves, id)
	return nil
}

var _ ShelfRepository = (*MemoryShelfRepository)(nil)
