package repository

import (
	"context"
	"errors"

	"catchup-feed/internal/domain/entity"
)

// ErrDuplicateFeedURL is returned by SourceRepository when the feed URL is
// already taken by another source.
//   - Create: only a live (non-deleted) source conflicts. A conflict with a
//     soft-deleted row is not an error: the row is resurrected instead
//     (deleted_at cleared, fields overwritten with the request values).
//   - Update: any other row conflicts, soft-deleted ones included, because
//     the UNIQUE constraint spans them.
var ErrDuplicateFeedURL = errors.New("feed URL already exists")

// SourceSearchFilters contains optional filters for source search
type SourceSearchFilters struct {
	Category *string // Optional: Filter by category (台本のコーナー分け単位)
	Active   *bool   // Optional: Filter by active status
}

type SourceRepository interface {
	Get(ctx context.Context, id int64) (*entity.Source, error)
	List(ctx context.Context) ([]*entity.Source, error)
	ListActive(ctx context.Context) ([]*entity.Source, error)
	Search(ctx context.Context, keyword string) ([]*entity.Source, error)
	SearchWithFilters(ctx context.Context, keywords []string, filters SourceSearchFilters) ([]*entity.Source, error)
	Create(ctx context.Context, source *entity.Source) error
	// Update returns entity.ErrNotFound when no live row has source.ID.
	Update(ctx context.Context, source *entity.Source) error
	Delete(ctx context.Context, id int64) error
}
