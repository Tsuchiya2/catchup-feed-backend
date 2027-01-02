package source_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/handler/http/source"
	"catchup-feed/internal/repository"
	srcUC "catchup-feed/internal/usecase/source"
)

const (
	maskedMsg    = "internal server error"
	duplicateMsg = "source with this feed URL already exists"
)

func assertErrorResponse(t *testing.T, rr *httptest.ResponseRecorder, wantCode int, wantMsg string) {
	t.Helper()
	assert.Equal(t, wantCode, rr.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
	assert.Equal(t, map[string]string{"error": wantMsg}, body)
}

// 保存(追加・更新)に共通する、repo のエラーごとの応答(D-55 (2))。
// SafeError は文言の部分一致で公開の可否を決めるため、公開してよい語
// ("invalid" など)を含む DB エラーも 500 なら伏せられることを確認する。
var repoErrorCases = []struct {
	name     string
	err      error
	wantCode int
	wantMsg  string
}{
	{"duplicate feed URL", fmt.Errorf("op: %w", repository.ErrDuplicateFeedURL), http.StatusConflict, duplicateMsg},
	{"db failure", errors.New("dial tcp: connection refused"), http.StatusInternalServerError, maskedMsg},
	{"db failure with a safe word", errors.New("ERROR: invalid byte sequence (SQLSTATE 22021)"), http.StatusInternalServerError, maskedMsg},
	{"timeout", fmt.Errorf("op: %w", context.DeadlineExceeded), http.StatusInternalServerError, maskedMsg},
}

func TestCreateHandler_RepoErrors(t *testing.T) {
	for _, tt := range repoErrorCases {
		t.Run(tt.name, func(t *testing.T) {
			h := source.CreateHandler{Svc: srcUC.Service{Repo: &stubCreateRepo{createErr: tt.err}}}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/sources", strings.NewReader(
				`{"name":"n","feedURL":"https://example.com/feed","category":"dev"}`)))
			assertErrorResponse(t, rr, tt.wantCode, tt.wantMsg)
		})
	}
}

func TestUpdateHandler_RepoErrors(t *testing.T) {
	serve := func(repo *stubUpdateRepo) *httptest.ResponseRecorder {
		h := source.UpdateHandler{Svc: srcUC.Service{Repo: repo}}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, "/sources/1", strings.NewReader(
			`{"feedURL":"https://example.com/other"}`)))
		return rr
	}
	existing := func() *entity.Source {
		return &entity.Source{ID: 1, Name: "n", FeedURL: "https://example.com/feed", Category: "dev", Kind: "rss"}
	}

	for _, tt := range repoErrorCases {
		t.Run(tt.name, func(t *testing.T) {
			assertErrorResponse(t, serve(&stubUpdateRepo{source: existing(), updateErr: tt.err}), tt.wantCode, tt.wantMsg)
		})
	}
	t.Run("deleted between get and update", func(t *testing.T) {
		rr := serve(&stubUpdateRepo{source: existing(), updateErr: fmt.Errorf("op: %w", entity.ErrNotFound)})
		assertErrorResponse(t, rr, http.StatusNotFound, "source not found")
	})
	t.Run("db failure on get", func(t *testing.T) {
		rr := serve(&stubUpdateRepo{getErr: errors.New("connection refused")})
		assertErrorResponse(t, rr, http.StatusInternalServerError, maskedMsg)
	})
}

// 入力エラーは 400 のまま、文言も従来どおり(frontend が対応づける契約、
// D-55 (1))。maskedMsg の行は SafeError の許可語を含まないため従来から
// 伏せられているもので、その現状を固定する。
func TestSaveHandlers_InputErrorsStay400(t *testing.T) {
	longURL := "https://example.com/" + strings.Repeat("a", 2048)
	tests := []struct {
		name    string
		feedURL string
		kind    string
		wantMsg string
	}{
		{name: "unknown kind", feedURL: "https://example.com/feed", kind: "webring",
			wantMsg: "validation error on field 'kind': must be one of rss, youtube, podcast, newsletter"},
		{name: "unparsable URL", feedURL: "https://exa mple.com/feed",
			wantMsg: `validate feed URL: parse URL: parse "https://exa mple.com/feed": invalid character " " in host name`},
		{name: "unparsable URL (masked)", feedURL: "://example.com", wantMsg: maskedMsg},
		{name: "scheme", feedURL: "ftp://example.com/feed", wantMsg: maskedMsg},
		{name: "no host", feedURL: "https:///feed", wantMsg: maskedMsg},
		{name: "private network", feedURL: "http://127.0.0.1/feed", wantMsg: maskedMsg},
		{name: "too long", feedURL: longURL, wantMsg: maskedMsg},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{
				"name": "n", "category": "dev", "feedURL": tt.feedURL, "kind": tt.kind,
			})
			require.NoError(t, err)

			rr := httptest.NewRecorder()
			source.CreateHandler{Svc: srcUC.Service{Repo: &stubCreateRepo{}}}.ServeHTTP(rr,
				httptest.NewRequest(http.MethodPost, "/sources", strings.NewReader(string(body))))
			assertErrorResponse(t, rr, http.StatusBadRequest, tt.wantMsg)

			rr = httptest.NewRecorder()
			repo := &stubUpdateRepo{source: &entity.Source{ID: 1, Name: "n", FeedURL: "https://example.com/feed", Category: "dev", Kind: "rss"}}
			source.UpdateHandler{Svc: srcUC.Service{Repo: repo}}.ServeHTTP(rr,
				httptest.NewRequest(http.MethodPut, "/sources/1", strings.NewReader(string(body))))
			assertErrorResponse(t, rr, http.StatusBadRequest, tt.wantMsg)
		})
	}
}
