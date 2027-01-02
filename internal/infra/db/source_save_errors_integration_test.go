package db

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
	hsrc "catchup-feed/internal/handler/http/source"
	pgRepo "catchup-feed/internal/infra/adapter/persistence/postgres"
	srcUC "catchup-feed/internal/usecase/source"
)

// TestSourceSaveErrors_RealPostgres checks the status classification of
// POST /sources and PUT /sources/{id} (D-55 (2)) from the handler down to
// the errors a real PostgreSQL returns. Skipped unless TEST_DATABASE_URL is
// set.
func TestSourceSaveErrors_RealPostgres(t *testing.T) {
	conn := openTestDB(t)
	require.NoError(t, MigrateUp(conn))

	ctx := context.Background()
	repo := pgRepo.NewSourceRepo(conn)
	svc := srcUC.Service{Repo: repo}
	prefix := fmt.Sprintf("https://saveerrors.example.com/%d/", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = conn.Exec(`DELETE FROM sources WHERE feed_url LIKE $1`, prefix+"%") })

	add := func(name string) *entity.Source {
		s := &entity.Source{Name: name, FeedURL: prefix + name, Category: "dev", Active: true}
		require.NoError(t, repo.Create(ctx, s))
		return s
	}
	live, other, deleted := add("live"), add("other"), add("deleted")
	require.NoError(t, repo.Delete(ctx, deleted.ID))

	send := func(ctx context.Context, h http.Handler, method, path string, fields map[string]string) (int, string) {
		body, err := json.Marshal(fields)
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(string(body))))
		var res struct {
			Error string `json:"error"`
		}
		if rr.Body.Len() > 0 {
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &res))
		}
		return rr.Code, res.Error
	}
	create := func(ctx context.Context, name, feedURL string) (int, string) {
		return send(ctx, hsrc.CreateHandler{Svc: svc}, http.MethodPost, "/sources",
			map[string]string{"name": name, "feedURL": feedURL, "category": "dev"})
	}
	update := func(ctx context.Context, id int64, fields map[string]string) (int, string) {
		return send(ctx, hsrc.UpdateHandler{Svc: svc}, http.MethodPut, fmt.Sprintf("/sources/%d", id), fields)
	}
	check := func(wantCode int, wantMsg string) func(int, string) {
		return func(code int, msg string) {
			t.Helper()
			assert.Equal(t, wantCode, code)
			assert.Equal(t, wantMsg, msg)
		}
	}
	const duplicate, masked = "source with this feed URL already exists", "internal server error"

	// 重複: 有効な行への追加、有効な行・論理削除済みの行への更新。
	check(http.StatusConflict, duplicate)(create(ctx, "dup", live.FeedURL))
	check(http.StatusConflict, duplicate)(update(ctx, other.ID, map[string]string{"feedURL": live.FeedURL}))
	check(http.StatusConflict, duplicate)(update(ctx, other.ID, map[string]string{"feedURL": deleted.FeedURL}))

	// 失敗した更新は両方の行を変えない。
	got, err := repo.Get(ctx, other.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, other.FeedURL, got.FeedURL)
	got, err = repo.Get(ctx, deleted.ID)
	require.NoError(t, err)
	assert.Nil(t, got, "a failed update must not resurrect the deleted source")

	// 自分自身の URL を送る更新(編集画面の通常の保存)は重複ではない。
	check(http.StatusNoContent, "")(update(ctx, live.ID, map[string]string{"name": "renamed", "feedURL": live.FeedURL}))

	// 対象なし(論理削除済み)。
	check(http.StatusNotFound, "source not found")(update(ctx, deleted.ID, map[string]string{"name": "x"}))

	// DB 側のエラーは 500。NUL 文字を拒否する PostgreSQL の文言は
	// SafeError の許可語 "invalid" を含むが、500 なので伏せられる。
	check(http.StatusInternalServerError, masked)(create(ctx, "nul\x00", prefix+"nul"))
	check(http.StatusInternalServerError, masked)(update(ctx, live.ID, map[string]string{"name": "nul\x00"}))

	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	check(http.StatusInternalServerError, masked)(create(expired, "late", prefix+"late"))
	check(http.StatusInternalServerError, masked)(update(expired, live.ID, map[string]string{"name": "late"}))

	// 論理削除済みの URL の追加は、従来どおり同じ行の復活として成功する。
	check(http.StatusCreated, "")(create(ctx, "revived", deleted.FeedURL))
	got, err = repo.Get(ctx, deleted.ID)
	require.NoError(t, err)
	require.NotNil(t, got, "the deleted row is resurrected with its old id")
	assert.Equal(t, "revived", got.Name)
}
