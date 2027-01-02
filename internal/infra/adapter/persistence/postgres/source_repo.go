package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/pkg/search"
	"catchup-feed/internal/repository"
)

// sourceColumns is the §4 sources column list used by every SELECT.
// deleted_at is deliberately not scanned: soft-deleted rows are filtered
// out by every read path, so callers never observe a deleted source.
const sourceColumns = "id, name, feed_url, category, lang, kind, active, created_at"

type SourceRepo struct{ db *sql.DB }

func NewSourceRepo(db *sql.DB) repository.SourceRepository {
	return &SourceRepo{db: db}
}

// scanner abstracts *sql.Row / *sql.Rows for shared scan helpers.
type scanner interface {
	Scan(dest ...any) error
}

func scanSource(s scanner) (*entity.Source, error) {
	var source entity.Source
	if err := s.Scan(
		&source.ID, &source.Name, &source.FeedURL, &source.Category,
		&source.Lang, &source.Kind, &source.Active, &source.CreatedAt,
	); err != nil {
		return nil, err
	}
	return &source, nil
}

func (repo *SourceRepo) querySources(ctx context.Context, op, query string, args ...any) ([]*entity.Source, error) {
	rows, err := repo.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _ = rows.Close() }()

	sources := make([]*entity.Source, 0, 50)
	for rows.Next() {
		source, err := scanSource(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", op, err)
		}
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

func (repo *SourceRepo) Get(ctx context.Context, id int64) (*entity.Source, error) {
	query := `
SELECT ` + sourceColumns + `
FROM sources
WHERE id = $1
  AND deleted_at IS NULL
LIMIT 1`
	source, err := scanSource(repo.db.QueryRowContext(ctx, query, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("Get: %w", err)
	}
	return source, nil
}

func (repo *SourceRepo) List(ctx context.Context) ([]*entity.Source, error) {
	query := `
SELECT ` + sourceColumns + `
FROM sources
WHERE deleted_at IS NULL
ORDER BY id ASC`
	return repo.querySources(ctx, "List", query)
}

func (repo *SourceRepo) ListActive(ctx context.Context) ([]*entity.Source, error) {
	query := `
SELECT ` + sourceColumns + `
FROM sources
WHERE active = TRUE
  AND deleted_at IS NULL
ORDER BY id ASC`
	return repo.querySources(ctx, "ListActive", query)
}

func (repo *SourceRepo) Search(ctx context.Context, kw string) ([]*entity.Source, error) {
	query := `
SELECT ` + sourceColumns + `
FROM sources
WHERE (name     ILIKE $1
   OR  feed_url ILIKE $1)
  AND deleted_at IS NULL
ORDER BY id ASC`
	return repo.querySources(ctx, "Search", query, "%"+kw+"%")
}

// SearchWithFilters searches sources with multi-keyword AND logic and optional filters
func (repo *SourceRepo) SearchWithFilters(
	ctx context.Context,
	keywords []string,
	filters repository.SourceSearchFilters,
) ([]*entity.Source, error) {
	// Apply search timeout to prevent long-running queries
	ctx, cancel := context.WithTimeout(ctx, search.DefaultSearchTimeout)
	defer cancel()

	// Build WHERE clause conditions. Soft-deleted rows are always excluded.
	conditions := []string{"deleted_at IS NULL"}
	var args []interface{}
	paramIndex := 1

	// Add keyword conditions (AND logic between keywords, OR logic within each keyword)
	for _, kw := range keywords {
		escapedKeyword := search.EscapeILIKE(kw)
		conditions = append(conditions, fmt.Sprintf(
			"(name ILIKE $%d OR feed_url ILIKE $%d)",
			paramIndex, paramIndex,
		))
		args = append(args, escapedKeyword)
		paramIndex++
	}

	// Add category filter if provided
	if filters.Category != nil {
		conditions = append(conditions, fmt.Sprintf("category = $%d", paramIndex))
		args = append(args, *filters.Category)
		paramIndex++
	}

	// Add active filter if provided
	if filters.Active != nil {
		conditions = append(conditions, fmt.Sprintf("active = $%d", paramIndex))
		args = append(args, *filters.Active)
	}

	// Build final query with dynamic WHERE clause
	query := `
SELECT ` + sourceColumns + `
FROM sources
WHERE ` + strings.Join(conditions, "\n  AND ") + `
ORDER BY id ASC`

	return repo.querySources(ctx, "SearchWithFilters", query, args...)
}

// Create inserts a new source. feed_url has a UNIQUE constraint that spans
// soft-deleted rows too, so re-registering a previously deleted URL cannot
// INSERT a fresh row; instead the deleted row is resurrected in place
// (deleted_at cleared, name/category/lang/kind/active overwritten with the
// request values — the old id is kept so past articles stay attached).
// A conflict with a live (non-deleted) row is a real duplicate and returns
// repository.ErrDuplicateFeedURL.
func (repo *SourceRepo) Create(ctx context.Context, source *entity.Source) error {
	if source.Lang == "" {
		source.Lang = entity.DefaultSourceLang
	}
	if source.Kind == "" {
		source.Kind = entity.DefaultSourceKind
	}
	const query = `
INSERT INTO sources (name, feed_url, category, lang, kind, active)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (feed_url) DO UPDATE SET
       name       = EXCLUDED.name,
       category   = EXCLUDED.category,
       lang       = EXCLUDED.lang,
       kind       = EXCLUDED.kind,
       active     = EXCLUDED.active,
       deleted_at = NULL
WHERE sources.deleted_at IS NOT NULL
RETURNING id, created_at`
	err := repo.db.QueryRowContext(ctx, query,
		source.Name, source.FeedURL, source.Category, source.Lang, source.Kind, source.Active,
	).Scan(&source.ID, &source.CreatedAt)
	if err == sql.ErrNoRows {
		// Conflict with a live row: the DO UPDATE ... WHERE guard filtered
		// it out, so nothing was inserted or updated.
		return fmt.Errorf("Create: %w", repository.ErrDuplicateFeedURL)
	}
	if err != nil {
		return fmt.Errorf("Create: %w", err)
	}
	return nil
}

// Update overwrites a live source. Moving feed_url onto another row's URL
// violates the UNIQUE constraint — for soft-deleted rows too — and returns
// repository.ErrDuplicateFeedURL. A missing or soft-deleted id returns
// entity.ErrNotFound.
func (repo *SourceRepo) Update(ctx context.Context, source *entity.Source) error {
	if source.Lang == "" {
		source.Lang = entity.DefaultSourceLang
	}
	if source.Kind == "" {
		source.Kind = entity.DefaultSourceKind
	}
	const query = `
UPDATE sources SET
       name     = $1,
       feed_url = $2,
       category = $3,
       lang     = $4,
       kind     = $5,
       active   = $6
WHERE id = $7
  AND deleted_at IS NULL`
	res, err := repo.db.ExecContext(ctx, query,
		source.Name, source.FeedURL, source.Category,
		source.Lang, source.Kind, source.Active, source.ID,
	)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
		return fmt.Errorf("Update: %w", repository.ErrDuplicateFeedURL)
	}
	if err != nil {
		return fmt.Errorf("Update: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("Update: no rows affected: %w", entity.ErrNotFound)
	}
	return nil
}

// Delete soft-deletes a source: articles keep a NOT NULL FK to sources, so
// a physical DELETE fails with articles_source_id_fkey on any source that
// has been crawled. The row is kept with deleted_at set (active is dropped
// too so no read path can ever pick it up) and every read query filters on
// deleted_at IS NULL.
func (repo *SourceRepo) Delete(ctx context.Context, id int64) error {
	const query = `
UPDATE sources SET
       deleted_at = now(),
       active     = FALSE
WHERE id = $1
  AND deleted_at IS NULL`
	res, err := repo.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("Delete: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("Delete: no rows affected")
	}
	return nil
}
