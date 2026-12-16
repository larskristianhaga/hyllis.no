package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/uptrace/bun"

	"github.com/larskristianhaga/hyllis.no/internal/library"
)

// ShelfRepository is a Postgres-backed implementation of
// library.ShelfRepository, built on the Bun ORM.
type ShelfRepository struct {
	db dbtx
}

// NewShelfRepository builds a ShelfRepository. db is typically a *bun.DB in
// production or a bun.Tx in tests.
func NewShelfRepository(db dbtx) *ShelfRepository {
	return &ShelfRepository{db: db}
}

// shelfModel is Bun's row-mapped view of the shelves table. See bookModel's
// doc comment for why this is kept separate from library.Shelf.
type shelfModel struct {
	bun.BaseModel `bun:"table:shelves"`

	ID        string       `bun:"id,pk,nullzero,default:gen_random_uuid()"`
	UserID    string       `bun:"user_id"`
	Name      string       `bun:"name"`
	Position  int          `bun:"position"`
	CreatedAt sql.NullTime `bun:"created_at,nullzero,default:now()"`
}

func toShelf(m *shelfModel) *library.Shelf {
	s := &library.Shelf{
		ID:       m.ID,
		UserID:   m.UserID,
		Name:     m.Name,
		Position: m.Position,
	}
	if m.CreatedAt.Valid {
		s.CreatedAt = m.CreatedAt.Time
	}
	return s
}

func fromShelf(s *library.Shelf) *shelfModel {
	return &shelfModel{
		ID:       s.ID,
		UserID:   s.UserID,
		Name:     s.Name,
		Position: s.Position,
	}
}

func (r *ShelfRepository) Create(ctx context.Context, s *library.Shelf) error {
	m := fromShelf(s)
	_, err := r.db.NewInsert().Model(m).Returning("id, created_at").Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return library.ErrDuplicateShelf
		}
		return fmt.Errorf("db: create shelf: %w", err)
	}
	s.ID = m.ID
	if m.CreatedAt.Valid {
		s.CreatedAt = m.CreatedAt.Time
	}
	return nil
}

func (r *ShelfRepository) GetByID(ctx context.Context, id string) (*library.Shelf, error) {
	var m shelfModel
	err := r.db.NewSelect().Model(&m).Where("id = ?", id).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, library.ErrNotFound
		}
		return nil, fmt.Errorf("db: get shelf by id: %w", err)
	}
	return toShelf(&m), nil
}

// ListByUser returns userID's shelves top to bottom. created_at and id break
// position ties so the order never shifts between two reads.
func (r *ShelfRepository) ListByUser(ctx context.Context, userID string) ([]*library.Shelf, error) {
	var models []shelfModel
	err := r.db.NewSelect().Model(&models).
		Where("user_id = ?", userID).
		OrderExpr("position ASC, created_at ASC, id ASC").
		Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("db: list shelves: %w", err)
	}
	out := make([]*library.Shelf, 0, len(models))
	for i := range models {
		out = append(out, toShelf(&models[i]))
	}
	return out, nil
}

func (r *ShelfRepository) Update(ctx context.Context, s *library.Shelf) error {
	m := fromShelf(s)
	res, err := r.db.NewUpdate().Model(m).Column("name", "position").Where("id = ?", m.ID).Exec(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return library.ErrDuplicateShelf
		}
		return fmt.Errorf("db: update shelf: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound
	}
	return nil
}

// Delete removes the shelf row. The books on it stay in the library and
// become un-placed, which the shelf_id foreign key's ON DELETE SET NULL
// does for us (migration 000015).
func (r *ShelfRepository) Delete(ctx context.Context, id string) error {
	res, err := r.db.NewDelete().Model((*shelfModel)(nil)).Where("id = ?", id).Exec(ctx)
	if err != nil {
		return fmt.Errorf("db: delete shelf: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return library.ErrNotFound
	}
	return nil
}

var _ library.ShelfRepository = (*ShelfRepository)(nil)
