package db

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/feed"
	pgRepo "catchup-feed/internal/infra/adapter/persistence/postgres"
	"catchup-feed/internal/jobs"
)

// TestLegacyPrivateData_RealPostgres proves that rows written before D-50 —
// a private episode with 'quiz' / 'review' / 'book_review' segments and
// 'book_ingest' jobs — neither leak to the public feed nor break the readers
// that can still meet them.
func TestLegacyPrivateData_RealPostgres(t *testing.T) {
	conn := openTestDB(t)
	require.NoError(t, MigrateUp(conn))
	ctx := context.Background()
	nano := time.Now().UnixNano()

	exec := func(query string, args ...any) {
		t.Helper()
		_, err := conn.Exec(query, args...)
		require.NoError(t, err)
	}
	insert := func(query string, args ...any) (id int64) {
		t.Helper()
		require.NoError(t, conn.QueryRow(query, args...).Scan(&id))
		return id
	}
	cleanup := func(query string, args ...any) {
		t.Cleanup(func() { _, _ = conn.Exec(query, args...) })
	}

	// ---- 記事・エピソード: 同じ published_at の公開版と私的版 ----
	sourceID := insert(`INSERT INTO sources (name, feed_url, category, active)
		VALUES ('legacy-test', $1, 'dev', false) RETURNING id`, fmt.Sprintf("https://legacy.example.com/%d.rss", nano))
	cleanup(`DELETE FROM sources WHERE id = $1`, sourceID)
	articleID := insert(`INSERT INTO articles (source_id, url, title) VALUES ($1, $2, 'legacy') RETURNING id`,
		sourceID, fmt.Sprintf("https://legacy.example.com/%d", nano))
	cleanup(`DELETE FROM articles WHERE id = $1`, articleID)
	exec(`INSERT INTO summaries (article_id, body, provider) VALUES ($1, 's', 'gemini')`, articleID)
	cleanup(`DELETE FROM summaries WHERE article_id = $1`, articleID)

	audioDir := t.TempDir()
	publishedAt := time.Now()
	insertEpisode := func(kind string) int64 {
		path := filepath.Join(audioDir, kind+".mp3")
		require.NoError(t, os.WriteFile(path, []byte("audio"), 0o600))
		id := insert(`INSERT INTO episodes (feed_kind, title, show_notes, audio_path, audio_bytes, duration_sec, published_at)
			VALUES ($1, $2, 'n', $3, 5, 1, $4) RETURNING id`, kind, "legacy "+kind, path, publishedAt)
		cleanup(`DELETE FROM episodes WHERE id = $1`, id)
		cleanup(`DELETE FROM segments WHERE episode_id = $1`, id)
		return id
	}
	publicID := insertEpisode(entity.FeedKindPublic)
	privateID := insertEpisode(entity.FeedKindPrivate)
	exec(`INSERT INTO segments (episode_id, position, kind, article_id, script) VALUES ($1, 1, 'news', $2, 's')`,
		privateID, articleID)
	legacyKinds := []string{"quiz", "review", "book_review"}
	for i, kind := range legacyKinds {
		exec(`INSERT INTO segments (episode_id, position, kind, script) VALUES ($1, $2, $3, 's')`,
			privateID, i+2, kind)
	}

	// ---- 公開経路: 実 DB の行に対して私的エピソードは一覧に出ず 404 ----
	plaintext, hash, err := entity.GenerateFeedToken()
	require.NoError(t, err)
	subscriberID := insert(`INSERT INTO subscribers (name) VALUES ('legacy-test') RETURNING id`)
	cleanup(`DELETE FROM subscribers WHERE id = $1`, subscriberID)
	tokenID := insert(`INSERT INTO feed_tokens (subscriber_id, token_hash) VALUES ($1, $2) RETURNING id`, subscriberID, hash)
	cleanup(`DELETE FROM feed_tokens WHERE id = $1`, tokenID)
	cleanup(`DELETE FROM feed_access_logs WHERE token_id = $1`, tokenID)

	episodes := pgRepo.NewEpisodeRepo(conn)
	logger := slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	feed.NewServer(feed.Config{PublicBaseURL: "https://radio.example.com", AudioDir: audioDir, MaxItems: 30},
		episodes, pgRepo.NewFeedTokenRepo(conn), pgRepo.NewFeedAccessLogRepo(conn), logger).
		RegisterPublic(mux, nil)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/feeds/"+plaintext+path, nil))
		return rec
	}

	list := get("/feed.xml")
	require.Equal(t, http.StatusOK, list.Code)
	assert.Contains(t, list.Body.String(), fmt.Sprintf("/episodes/%d.mp3", publicID))
	assert.NotContains(t, list.Body.String(), fmt.Sprintf("/episodes/%d.mp3", privateID))
	assert.NotContains(t, list.Body.String(), "legacy private")
	assert.Equal(t, http.StatusOK, get(fmt.Sprintf("/episodes/%d.mp3", publicID)).Code)
	assert.Equal(t, http.StatusNotFound, get(fmt.Sprintf("/episodes/%d.mp3", privateID)).Code)

	// ---- segments: 廃止した kind も読め、放送済み判定も従来どおり ----
	segments, err := episodes.ListSegments(ctx, privateID)
	require.NoError(t, err)
	require.Len(t, segments, 4)
	for i, kind := range legacyKinds {
		assert.Equal(t, kind, segments[i+1].Kind)
	}
	articles, err := pgRepo.NewRadioArticleRepo(conn).ListSummarizedSince(ctx, publishedAt.Add(-time.Hour), 1000)
	require.NoError(t, err)
	for _, article := range articles {
		assert.NotEqual(t, articleID, article.ID, "私的版でしか放送していない記事も放送済みのまま")
	}

	// ---- jobs: 残った book_ingest は claim も掃き戻しもされない ----
	insertJob := func(status string) int64 {
		id := insert(`INSERT INTO jobs (kind, status, attempts, payload)
			VALUES ('book_ingest', $1, 1, '{"file_path":"/books/a.pdf","title":"a"}') RETURNING id`, status)
		cleanup(`DELETE FROM jobs WHERE id = $1`, id)
		return id
	}
	pendingID, runningID := insertJob(entity.JobStatusPending), insertJob(entity.JobStatusRunning)
	// 番兵: これが処理された時点で、先に積まれた book_ingest は見送られている。
	sentinelID := insert(`INSERT INTO jobs (kind) VALUES ('legacy_test_sentinel') RETURNING id`)
	cleanup(`DELETE FROM jobs WHERE id = $1`, sentinelID)

	runCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	handled := false
	consumer := &jobs.Consumer{
		Jobs: pgRepo.NewJobRepo(conn),
		Handlers: map[string]jobs.Handler{"legacy_test_sentinel": jobs.HandlerFunc(
			func(context.Context, *entity.Job) error { handled = true; stop(); return nil })},
		PollInterval: 10 * time.Millisecond,
		Logger:       logger,
	}
	require.ErrorIs(t, consumer.Run(runCtx), context.Canceled)
	assert.True(t, handled)

	for id, want := range map[int64]string{pendingID: entity.JobStatusPending, runningID: entity.JobStatusRunning} {
		var status string
		var attempts int
		require.NoError(t, conn.QueryRow(`SELECT status, attempts FROM jobs WHERE id = $1`, id).Scan(&status, &attempts))
		assert.Equal(t, want, status)
		assert.Equal(t, 1, attempts)
	}
}
