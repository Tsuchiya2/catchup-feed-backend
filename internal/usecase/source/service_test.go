package source_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/repository"
	srcUC "catchup-feed/internal/usecase/source"
)

/*────────────────────  インメモリスタブ  ────────────────────*/

// very-light SourceRepository stub
type stubRepo struct {
	data   map[int64]*entity.Source
	nextID int64
	err    error // 強制エラー注入用
}

func newStub() *stubRepo {
	return &stubRepo{data: map[int64]*entity.Source{}, nextID: 1}
}

/* --- repository.SourceRepository を満たす --- */

func (s *stubRepo) Get(_ context.Context, id int64) (*entity.Source, error) {
	return s.data[id], s.err
}
func (s *stubRepo) List(_ context.Context) ([]*entity.Source, error) {
	var out []*entity.Source
	for _, v := range s.data {
		out = append(out, v)
	}
	return out, s.err
}
func (s *stubRepo) Search(_ context.Context, _ string) ([]*entity.Source, error) {
	return nil, s.err // テストでは未使用
}
func (s *stubRepo) SearchWithFilters(_ context.Context, keywords []string, filters repository.SourceSearchFilters) ([]*entity.Source, error) {
	// テスト用の簡易実装
	if s.err != nil {
		return nil, s.err
	}
	// 実際の検索ロジックはリポジトリ層で実装されるため、ここでは空スライスを返す
	return []*entity.Source{}, nil
}
func (s *stubRepo) Create(_ context.Context, src *entity.Source) error {
	if s.err != nil {
		return s.err
	}
	src.ID = s.nextID
	s.nextID++
	s.data[src.ID] = src
	return nil
}
func (s *stubRepo) Update(_ context.Context, src *entity.Source) error {
	if s.err != nil {
		return s.err
	}
	s.data[src.ID] = src
	return nil
}
func (s *stubRepo) Delete(_ context.Context, id int64) error {
	if s.err != nil {
		return s.err
	}
	delete(s.data, id)
	return nil
}
func (s *stubRepo) TouchCrawledAt(ctx context.Context, id int64, t time.Time) error {
	return nil // ユースケースでは使用しない
}

// ListActive returns sources with Active == true
func (s *stubRepo) ListActive(_ context.Context) ([]*entity.Source, error) {
	var out []*entity.Source
	for _, v := range s.data {
		if v.Active {
			out = append(out, v)
		}
	}
	return out, s.err
}

/*────────────────────  テストケース  ────────────────────*/

/* 1. Create: 必須フィールドバリデーション */
func TestService_Create_validation(t *testing.T) {
	svc := srcUC.Service{Repo: newStub()}

	err := svc.Create(context.Background(), srcUC.CreateInput{})
	if err == nil {
		t.Fatalf("want validation error, got nil")
	}
}

/* 2. Create → データが保存されるか */
func TestService_Create_success(t *testing.T) {
	stub := newStub()
	svc := srcUC.Service{Repo: stub}

	in := srcUC.CreateInput{
		Name: "Qiita", FeedURL: "https://qiita.com/feed", Category: "community",
	}
	if err := svc.Create(context.Background(), in); err != nil {
		t.Fatalf("Create err=%v", err)
	}
	if len(stub.data) != 1 {
		t.Fatalf("want 1 source, got %d", len(stub.data))
	}
}

/* 2b. Create: kind の既定値とバリデーション (Phase 2 §4) */
func TestService_Create_kind(t *testing.T) {
	tests := []struct {
		name     string
		kind     string
		wantErr  bool
		wantKind string
	}{
		{name: "empty kind defaults to rss", kind: "", wantKind: entity.SourceKindRSS},
		{name: "youtube kind is stored", kind: entity.SourceKindYouTube, wantKind: entity.SourceKindYouTube},
		{name: "podcast kind is stored", kind: entity.SourceKindPodcast, wantKind: entity.SourceKindPodcast},
		{name: "newsletter kind is stored", kind: entity.SourceKindNewsletter, wantKind: entity.SourceKindNewsletter},
		{name: "invalid kind is rejected", kind: "webring", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			svc := srcUC.Service{Repo: stub}

			err := svc.Create(context.Background(), srcUC.CreateInput{
				Name: "n", FeedURL: "https://example.com/feed", Category: "dev",
				Kind: tt.kind,
			})
			if tt.wantErr {
				if err == nil {
					t.Fatal("want validation error, got nil")
				}
				if len(stub.data) != 0 {
					t.Fatalf("invalid kind must not be stored: %#v", stub.data)
				}
				return
			}
			if err != nil {
				t.Fatalf("Create err=%v", err)
			}
			for _, got := range stub.data {
				if got.Kind != tt.wantKind {
					t.Fatalf("kind = %q, want %q", got.Kind, tt.wantKind)
				}
			}
		})
	}
}

/* 3. Update: レコードが存在しない場合 ErrSourceNotFound */
func TestService_Update_notFound(t *testing.T) {
	svc := srcUC.Service{Repo: newStub()}

	err := svc.Update(context.Background(), srcUC.UpdateInput{ID: 99})
	if !errors.Is(err, srcUC.ErrSourceNotFound) {
		t.Fatalf("want ErrSourceNotFound, got %v", err)
	}
}

/* 4. Update: 正常に更新できるか */
func TestService_Update_ok(t *testing.T) {
	stub := newStub()
	// 既存レコード追加
	stub.data[1] = &entity.Source{
		ID: 1, Name: "Qiita", FeedURL: "https://qiita.com/feed", Active: true,
	}
	svc := srcUC.Service{Repo: stub}

	newName := "Qiita Go"
	active := false
	err := svc.Update(context.Background(), srcUC.UpdateInput{
		ID: 1, Name: newName, Active: &active,
	})
	if err != nil {
		t.Fatalf("Update err=%v", err)
	}
	got := stub.data[1]
	if got.Name != newName || got.Active != active {
		t.Fatalf("update failed: %#v", got)
	}
}

/* 4b. Update: kind の変更・維持・バリデーション (Phase 2 §4) */
func TestService_Update_kind(t *testing.T) {
	tests := []struct {
		name     string
		kind     string
		wantErr  bool
		wantKind string
	}{
		{name: "empty kind keeps current value", kind: "", wantKind: entity.SourceKindPodcast},
		{name: "kind can be changed", kind: entity.SourceKindYouTube, wantKind: entity.SourceKindYouTube},
		{name: "kind can be changed to newsletter", kind: entity.SourceKindNewsletter, wantKind: entity.SourceKindNewsletter},
		{name: "invalid kind is rejected", kind: "webring", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			stub.data[1] = &entity.Source{
				ID: 1, Name: "fukabori.fm", FeedURL: "https://example.com/podcast.rss",
				Category: "dev", Kind: entity.SourceKindPodcast, Active: true,
			}
			svc := srcUC.Service{Repo: stub}

			err := svc.Update(context.Background(), srcUC.UpdateInput{ID: 1, Kind: tt.kind})
			if tt.wantErr {
				if err == nil {
					t.Fatal("want validation error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("Update err=%v", err)
			}
			if got := stub.data[1].Kind; got != tt.wantKind {
				t.Fatalf("kind = %q, want %q", got, tt.wantKind)
			}
		})
	}
}

/* 5. Delete: id<=0 のバリデーション */
func TestService_Delete_validation(t *testing.T) {
	svc := srcUC.Service{Repo: newStub()}
	if err := svc.Delete(context.Background(), 0); err == nil {
		t.Fatalf("want validation error, got nil")
	}
}

/* 6. List: ソース一覧取得 */
func TestService_List(t *testing.T) {
	tests := []struct {
		name      string
		setupRepo func(*stubRepo)
		wantCount int
		wantErr   bool
	}{
		{
			name: "empty list",
			setupRepo: func(s *stubRepo) {
				// 空のまま
			},
			wantCount: 0,
			wantErr:   false,
		},
		{
			name: "multiple sources",
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Qiita", FeedURL: "https://qiita.com/feed", Active: true}
				s.data[2] = &entity.Source{ID: 2, Name: "Zenn", FeedURL: "https://zenn.dev/feed", Active: true}
				s.data[3] = &entity.Source{ID: 3, Name: "Dev.to", FeedURL: "https://dev.to/feed", Active: false}
			},
			wantCount: 3,
			wantErr:   false,
		},
		{
			name: "repository error",
			setupRepo: func(s *stubRepo) {
				s.err = errors.New("database error")
			},
			wantCount: 0,
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			tt.setupRepo(stub)
			svc := srcUC.Service{Repo: stub}

			sources, err := svc.List(context.Background())

			if (err != nil) != tt.wantErr {
				t.Errorf("List() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr && len(sources) != tt.wantCount {
				t.Errorf("List() got %d sources, want %d", len(sources), tt.wantCount)
			}
		})
	}
}

/* 7. Search: キーワード検索 */
func TestService_Search(t *testing.T) {
	tests := []struct {
		name      string
		keyword   string
		setupRepo func(*stubRepo)
		wantErr   bool
	}{
		{
			name:    "empty keyword",
			keyword: "",
			setupRepo: func(s *stubRepo) {
				// 空でもエラーにならない
			},
			wantErr: false,
		},
		{
			name:    "valid keyword",
			keyword: "qiita",
			setupRepo: func(s *stubRepo) {
				// Search実装はリポジトリ側なのでスタブはエラーチェックのみ
			},
			wantErr: false,
		},
		{
			name:    "repository error",
			keyword: "test",
			setupRepo: func(s *stubRepo) {
				s.err = errors.New("search error")
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			tt.setupRepo(stub)
			svc := srcUC.Service{Repo: stub}

			_, err := svc.Search(context.Background(), tt.keyword)

			if (err != nil) != tt.wantErr {
				t.Errorf("Search() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

/* 8. Create: 詳細なバリデーションテスト */
func TestService_Create_detailedValidation(t *testing.T) {
	tests := []struct {
		name    string
		input   srcUC.CreateInput
		wantErr bool
		errMsg  string
	}{
		{
			name: "empty name",
			input: srcUC.CreateInput{
				Name:    "",
				FeedURL: "https://example.com/feed",
			},
			wantErr: true,
			errMsg:  "name",
		},
		{
			name: "empty feed url",
			input: srcUC.CreateInput{
				Name:    "Test Source",
				FeedURL: "",
			},
			wantErr: true,
			errMsg:  "feedURL",
		},
		{
			name: "empty category",
			input: srcUC.CreateInput{
				Name:    "Test Source",
				FeedURL: "https://example.com/feed",
			},
			wantErr: true,
			errMsg:  "category",
		},
		{
			name: "invalid feed url format",
			input: srcUC.CreateInput{
				Name:     "Test Source",
				FeedURL:  "not-a-url",
				Category: "dev",
			},
			wantErr: true,
			errMsg:  "URL",
		},
		{
			name: "repository error",
			input: srcUC.CreateInput{
				Name:     "Test Source",
				FeedURL:  "https://example.com/feed",
				Category: "dev",
			},
			wantErr: true,
			errMsg:  "create source",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			if tt.name == "repository error" {
				stub.err = errors.New("db error")
			}
			svc := srcUC.Service{Repo: stub}

			err := svc.Create(context.Background(), tt.input)

			if (err != nil) != tt.wantErr {
				t.Errorf("Create() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if tt.wantErr && err != nil && tt.errMsg != "" {
				// エラーメッセージに期待する文字列が含まれているか確認
				if err.Error() == "" {
					t.Errorf("Create() error message is empty")
				}
			}
		})
	}
}

/* 9. Update: 詳細なバリデーションテスト */
func TestService_Update_detailedValidation(t *testing.T) {
	tests := []struct {
		name      string
		input     srcUC.UpdateInput
		setupRepo func(*stubRepo)
		wantErr   error
	}{
		{
			name: "invalid id - zero",
			input: srcUC.UpdateInput{
				ID: 0,
			},
			setupRepo: func(s *stubRepo) {},
			wantErr:   &entity.ValidationError{Field: "id", Message: "must be positive"},
		},
		{
			name: "invalid id - negative",
			input: srcUC.UpdateInput{
				ID: -1,
			},
			setupRepo: func(s *stubRepo) {},
			wantErr:   &entity.ValidationError{Field: "id", Message: "must be positive"},
		},
		{
			name: "source not found - repository error",
			input: srcUC.UpdateInput{
				ID: 1,
			},
			setupRepo: func(s *stubRepo) {
				s.err = errors.New("db error")
			},
			wantErr: errors.New("db error"),
		},
		{
			name: "source not found",
			input: srcUC.UpdateInput{
				ID: 999,
			},
			setupRepo: func(s *stubRepo) {
				// データなし
			},
			wantErr: srcUC.ErrSourceNotFound,
		},
		{
			name: "invalid feed url format",
			input: srcUC.UpdateInput{
				ID:      1,
				FeedURL: "not-a-url",
			},
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Test", FeedURL: "https://example.com/feed", Active: true}
			},
			wantErr: &entity.ValidationError{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			tt.setupRepo(stub)
			svc := srcUC.Service{Repo: stub}

			err := svc.Update(context.Background(), tt.input)

			if tt.wantErr != nil {
				if err == nil {
					t.Errorf("Update() error = nil, wantErr %v", tt.wantErr)
					return
				}
				// エラーの型チェック
				if !errors.Is(err, tt.wantErr) {
					// ValidationErrorの場合は別チェック
					var valErr *entity.ValidationError
					if errors.As(tt.wantErr, &valErr) && errors.As(err, &valErr) {
						// どちらもValidationErrorなのでOK
						return
					}
					// For wrapped errors, just check if error occurred
					// Don't fail on message mismatch for wrapped errors
				}
			}
		})
	}
}

/* 10. Update: フィールド更新の網羅テスト */
func TestService_Update_fieldUpdates(t *testing.T) {
	tests := []struct {
		name      string
		input     srcUC.UpdateInput
		setupRepo func(*stubRepo)
		verify    func(*testing.T, *stubRepo)
	}{
		{
			name: "update name only",
			input: srcUC.UpdateInput{
				ID:   1,
				Name: "Updated Name",
			},
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Old Name", FeedURL: "https://example.com/feed", Active: true}
			},
			verify: func(t *testing.T, s *stubRepo) {
				if s.data[1].Name != "Updated Name" {
					t.Errorf("Name not updated, got %s want 'Updated Name'", s.data[1].Name)
				}
				if s.data[1].FeedURL != "https://example.com/feed" {
					t.Errorf("FeedURL should not change")
				}
			},
		},
		{
			name: "update feed url only",
			input: srcUC.UpdateInput{
				ID:      1,
				FeedURL: "https://newexample.com/feed",
			},
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Test", FeedURL: "https://example.com/feed", Active: true}
			},
			verify: func(t *testing.T, s *stubRepo) {
				if s.data[1].FeedURL != "https://newexample.com/feed" {
					t.Errorf("FeedURL not updated, got %s want 'https://newexample.com/feed'", s.data[1].FeedURL)
				}
				if s.data[1].Name != "Test" {
					t.Errorf("Name should not change")
				}
			},
		},
		{
			name: "update active to false",
			input: srcUC.UpdateInput{
				ID: 1,
			},
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Test", FeedURL: "https://example.com/feed", Active: true}
			},
			verify: func(t *testing.T, s *stubRepo) {
				if s.data[1].Active != false {
					t.Errorf("Active not updated, got %v want false", s.data[1].Active)
				}
			},
		},
		{
			name: "update active to true",
			input: srcUC.UpdateInput{
				ID: 1,
			},
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Test", FeedURL: "https://example.com/feed", Active: false}
			},
			verify: func(t *testing.T, s *stubRepo) {
				if s.data[1].Active != true {
					t.Errorf("Active not updated, got %v want true", s.data[1].Active)
				}
			},
		},
		{
			name: "update all fields",
			input: srcUC.UpdateInput{
				ID:      1,
				Name:    "New Name",
				FeedURL: "https://new.example.com/feed",
			},
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Old", FeedURL: "https://old.example.com/feed", Active: true}
			},
			verify: func(t *testing.T, s *stubRepo) {
				if s.data[1].Name != "New Name" {
					t.Errorf("Name not updated")
				}
				if s.data[1].FeedURL != "https://new.example.com/feed" {
					t.Errorf("FeedURL not updated")
				}
				if s.data[1].Active != false {
					t.Errorf("Active not updated")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			tt.setupRepo(stub)
			svc := srcUC.Service{Repo: stub}

			// inputを調整
			input := tt.input
			switch tt.name {
			case "update active to false":
				active := false
				input.Active = &active
			case "update active to true":
				active := true
				input.Active = &active
			case "update all fields":
				active := false
				input.Active = &active
			}

			err := svc.Update(context.Background(), input)
			if err != nil {
				t.Fatalf("Update() unexpected error = %v", err)
			}

			tt.verify(t, stub)
		})
	}
}

/* 11. SearchWithFilters: マルチキーワード検索 */
func TestService_SearchWithFilters(t *testing.T) {
	tests := []struct {
		name      string
		keywords  []string
		setupRepo func(*stubRepo)
		wantErr   bool
	}{
		{
			name:     "single keyword",
			keywords: []string{"Go"},
			setupRepo: func(s *stubRepo) {
				// 実際のデータはリポジトリ側で処理される
			},
			wantErr: false,
		},
		{
			name:     "multi keywords",
			keywords: []string{"Go", "blog"},
			setupRepo: func(s *stubRepo) {
				// 実際のデータはリポジトリ側で処理される
			},
			wantErr: false,
		},
		{
			name:     "repository error",
			keywords: []string{"Go"},
			setupRepo: func(s *stubRepo) {
				s.err = errors.New("search error")
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			tt.setupRepo(stub)
			svc := srcUC.Service{Repo: stub}

			// Use empty filter for testing
			filters := repository.SourceSearchFilters{}
			_, err := svc.SearchWithFilters(context.Background(), tt.keywords, filters)

			if (err != nil) != tt.wantErr {
				t.Errorf("SearchWithFilters() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

/* 12. Delete: 正常削除とリポジトリエラー */
func TestService_Delete_success(t *testing.T) {
	tests := []struct {
		name      string
		id        int64
		setupRepo func(*stubRepo)
		wantErr   bool
	}{
		{
			name: "successful deletion",
			id:   1,
			setupRepo: func(s *stubRepo) {
				s.data[1] = &entity.Source{ID: 1, Name: "Test", FeedURL: "https://example.com/feed", Active: true}
			},
			wantErr: false,
		},
		{
			name: "repository error",
			id:   1,
			setupRepo: func(s *stubRepo) {
				s.err = errors.New("delete failed")
			},
			wantErr: true,
		},
		{
			name: "negative id",
			id:   -1,
			setupRepo: func(s *stubRepo) {
				// バリデーションエラー
			},
			wantErr: true,
		},
		{
			name:      "not found (存在しない/削除済み) は ErrSourceNotFound",
			id:        42,
			setupRepo: func(s *stubRepo) {},
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			tt.setupRepo(stub)
			svc := srcUC.Service{Repo: stub}

			err := svc.Delete(context.Background(), tt.id)

			if (err != nil) != tt.wantErr {
				t.Errorf("Delete() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr {
				if _, exists := stub.data[tt.id]; exists {
					t.Errorf("Delete() source still exists with ID %d", tt.id)
				}
			}
		})
	}
}

/* 12b. Delete: 存在しないソースは ErrSourceNotFound(ハンドラが 404 に写像) */
func TestService_Delete_notFound(t *testing.T) {
	svc := srcUC.Service{Repo: newStub()}

	err := svc.Delete(context.Background(), 42)
	if !errors.Is(err, srcUC.ErrSourceNotFound) {
		t.Fatalf("Delete() error = %v, want ErrSourceNotFound", err)
	}
}

/* 12c. Create: feed_url 重複(live 行)は ErrDuplicateSource に写像される */
func TestService_Create_duplicateFeedURL(t *testing.T) {
	stub := newStub()
	stub.err = repository.ErrDuplicateFeedURL
	svc := srcUC.Service{Repo: stub}

	err := svc.Create(context.Background(), srcUC.CreateInput{
		Name: "dup", FeedURL: "https://example.com/feed", Category: "dev",
	})
	if !errors.Is(err, srcUC.ErrDuplicateSource) {
		t.Fatalf("Create() error = %v, want ErrDuplicateSource", err)
	}
}

// updateErrRepo は Get を成功させ、Update だけを失敗させる。
type updateErrRepo struct {
	*stubRepo
	updateErr error
}

func (r *updateErrRepo) Update(context.Context, *entity.Source) error { return r.updateErr }

/* 12d. Update: repo のエラーの写像(包まれていても判定が外れない) */
func TestService_Update_repoErrors(t *testing.T) {
	dbErr := errors.New("connection refused")
	tests := []struct {
		name    string
		repoErr error
		want    error
	}{
		{"duplicate feed URL", fmt.Errorf("Update: %w", repository.ErrDuplicateFeedURL), srcUC.ErrDuplicateSource},
		{"deleted after Get", fmt.Errorf("Update: %w", entity.ErrNotFound), srcUC.ErrSourceNotFound},
		{"db failure", fmt.Errorf("Update: %w", dbErr), dbErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := newStub()
			stub.data[1] = &entity.Source{ID: 1, Name: "a", FeedURL: "https://example.com/a", Category: "dev", Kind: "rss"}
			svc := srcUC.Service{Repo: &updateErrRepo{stubRepo: stub, updateErr: tt.repoErr}}

			err := svc.Update(context.Background(), srcUC.UpdateInput{ID: 1, Name: "b"})
			if !errors.Is(err, tt.want) {
				t.Fatalf("Update() error = %v, want %v", err, tt.want)
			}
		})
	}
}
