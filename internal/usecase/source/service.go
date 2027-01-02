package source

import (
	"context"
	"errors"
	"fmt"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/repository"
)

// CreateInput represents the input parameters for creating a new source.
// Category drives the radio script corner assignment (§4) and is required;
// Lang defaults to 'en' when empty. Kind selects the content pipeline
// (Phase 2 §4: rss | youtube | podcast | newsletter) and defaults to 'rss'
// when empty.
type CreateInput struct {
	Name     string
	FeedURL  string
	Category string
	Lang     string
	Kind     string
}

// UpdateInput represents the input parameters for updating an existing source.
// Empty string fields and nil Active field will not be updated.
type UpdateInput struct {
	ID       int64
	Name     string
	FeedURL  string
	Category string
	Lang     string
	Kind     string
	Active   *bool
}

// Service provides source management use cases.
// It handles business logic for source operations and delegates persistence to the repository.
type Service struct {
	Repo repository.SourceRepository
}

// List retrieves all sources from the repository.
// Returns an error if the repository operation fails.
func (s *Service) List(ctx context.Context) ([]*entity.Source, error) {
	sources, err := s.Repo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sources: %w", err)
	}
	return sources, nil
}

// ListActive retrieves only active sources. Used for viewer requests
// (D-27 (3)): GET /sources is server-side forced to active=TRUE for the
// viewer role — not a client opt-in query parameter.
func (s *Service) ListActive(ctx context.Context) ([]*entity.Source, error) {
	sources, err := s.Repo.ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active sources: %w", err)
	}
	return sources, nil
}

// Search finds sources matching the given keyword.
// The search is performed against source names.
// Returns an error if the repository operation fails.
func (s *Service) Search(ctx context.Context, keyword string) ([]*entity.Source, error) {
	sources, err := s.Repo.Search(ctx, keyword)
	if err != nil {
		return nil, fmt.Errorf("search sources: %w", err)
	}
	return sources, nil
}

// SearchWithFilters searches sources with multi-keyword support and optional filters.
// Keywords are space-separated and use AND logic (all keywords must match).
// Filters are optional and applied if provided.
func (s *Service) SearchWithFilters(ctx context.Context, keywords []string, filters repository.SourceSearchFilters) ([]*entity.Source, error) {
	// Delegate to repository
	sources, err := s.Repo.SearchWithFilters(ctx, keywords, filters)
	if err != nil {
		return nil, fmt.Errorf("search sources with filters: %w", err)
	}
	return sources, nil
}

// Create creates a new source with the provided input.
// It validates the input data including feed URL format before creating the source.
// Returns a ValidationError if any input field is invalid.
// Returns ErrDuplicateSource when the feed URL is already registered on a
// live source. If the URL belongs to a soft-deleted source, that source is
// resurrected with the request values instead (repository contract).
func (s *Service) Create(ctx context.Context, in CreateInput) error {
	src := &entity.Source{
		Name:     in.Name,
		FeedURL:  in.FeedURL,
		Category: in.Category,
		Lang:     in.Lang,
		Kind:     in.Kind,
		Active:   true,
	}
	if err := src.Validate(); err != nil {
		return err
	}

	// URL形式検証
	if err := entity.ValidateURL(in.FeedURL); err != nil {
		return fmt.Errorf("validate feed URL: %w", err)
	}

	if err := s.Repo.Create(ctx, src); err != nil {
		if errors.Is(err, repository.ErrDuplicateFeedURL) {
			return ErrDuplicateSource
		}
		return fmt.Errorf("create source: %w", err)
	}
	return nil
}

// Update modifies an existing source with the provided input.
// Empty string fields and nil Active field will not be updated.
// Returns ErrSourceNotFound if the source does not exist.
// Returns a ValidationError if any updated field is invalid.
// Returns ErrDuplicateSource when the new feed URL belongs to another
// source, live or soft-deleted (unlike Create, nothing is resurrected).
func (s *Service) Update(ctx context.Context, in UpdateInput) error {
	if in.ID <= 0 {
		return &entity.ValidationError{Field: "id", Message: "must be positive"}
	}

	src, err := s.Repo.Get(ctx, in.ID)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	if src == nil {
		return ErrSourceNotFound
	}

	if in.Name != "" {
		src.Name = in.Name
	}
	if in.FeedURL != "" {
		// URL形式検証
		if err := entity.ValidateURL(in.FeedURL); err != nil {
			return fmt.Errorf("validate feed URL: %w", err)
		}
		src.FeedURL = in.FeedURL
	}
	if in.Category != "" {
		src.Category = in.Category
	}
	if in.Lang != "" {
		src.Lang = in.Lang
	}
	if in.Kind != "" {
		src.Kind = in.Kind
	}
	if in.Active != nil {
		src.Active = *in.Active
	}
	if src.Kind != "" && !entity.ValidSourceKind(src.Kind) {
		return &entity.ValidationError{Field: "kind", Message: "must be one of rss, youtube, podcast, newsletter"}
	}

	if err := s.Repo.Update(ctx, src); err != nil {
		switch {
		case errors.Is(err, repository.ErrDuplicateFeedURL):
			return ErrDuplicateSource
		case errors.Is(err, entity.ErrNotFound):
			// Get の後に別リクエストで削除された場合。
			return ErrSourceNotFound
		}
		return fmt.Errorf("update source: %w", err)
	}
	return nil
}

// Delete soft-deletes a source by its ID (repository contract: the row is
// kept for the articles FK; every read path hides it afterwards).
// Returns a ValidationError if the ID is not positive.
// Returns ErrSourceNotFound if the source does not exist or is already
// deleted — the handler maps this to 404 instead of a blanket 500.
func (s *Service) Delete(ctx context.Context, id int64) error {
	if id <= 0 {
		return &entity.ValidationError{Field: "id", Message: "must be positive"}
	}

	src, err := s.Repo.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("get source: %w", err)
	}
	if src == nil {
		return ErrSourceNotFound
	}

	if err := s.Repo.Delete(ctx, id); err != nil {
		return fmt.Errorf("delete source: %w", err)
	}
	return nil
}
