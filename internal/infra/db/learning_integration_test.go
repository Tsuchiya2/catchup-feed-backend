package db

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// learningFixture creates the FK targets a learning test needs (source →
// article, book, episode) and registers cleanup in reverse dependency
// order. Cleanup also sweeps the learning rows hanging off the fixture so
// a failed assertion never leaks stale pending logs into other tests.
type learningFixture struct {
	articleID int64
	bookID    int64
	episodeID int64
}

func newLearningFixture(t *testing.T, conn *sql.DB) learningFixture {
	t.Helper()
	nano := time.Now().UnixNano()

	var srcID int64
	require.NoError(t, conn.QueryRow(
		`INSERT INTO sources (name, feed_url, category, active)
		 VALUES ('learning-test', $1, 'dev', false) RETURNING id`,
		fmt.Sprintf("https://learning.example.com/%d.rss", nano)).Scan(&srcID))

	var f learningFixture
	require.NoError(t, conn.QueryRow(
		`INSERT INTO articles (source_id, url, title) VALUES ($1, $2, 'learning test article') RETURNING id`,
		srcID, fmt.Sprintf("https://learning.example.com/%d/a", nano)).Scan(&f.articleID))
	require.NoError(t, conn.QueryRow(
		`INSERT INTO books (title, file_path) VALUES ('learning test book', $1) RETURNING id`,
		fmt.Sprintf("/books/learning-%d.pdf", nano)).Scan(&f.bookID))
	require.NoError(t, conn.QueryRow(
		`INSERT INTO episodes (feed_kind, title, show_notes, audio_path, audio_bytes, duration_sec)
		 VALUES ('private', 'learning test ep', '', $1, 1, 1) RETURNING id`,
		fmt.Sprintf("/data/episodes/learning-%d.mp3", nano)).Scan(&f.episodeID))

	t.Cleanup(func() {
		_, _ = conn.Exec(`DELETE FROM review_logs WHERE item_id IN (
			SELECT id FROM learning_items WHERE article_id = $1 OR book_id = $2)`,
			f.articleID, f.bookID)
		_, _ = conn.Exec(`DELETE FROM learning_items WHERE article_id = $1 OR book_id = $2`,
			f.articleID, f.bookID)
		_, _ = conn.Exec(`DELETE FROM segments WHERE episode_id = $1`, f.episodeID)
		_, _ = conn.Exec(`DELETE FROM episodes WHERE id = $1`, f.episodeID)
		_, _ = conn.Exec(`DELETE FROM books WHERE id = $1`, f.bookID)
		_, _ = conn.Exec(`DELETE FROM articles WHERE id = $1`, f.articleID)
		_, _ = conn.Exec(`DELETE FROM sources WHERE id = $1`, srcID)
	})
	return f
}

// insertItem is a raw-SQL shortcut for arranging SRS states the repo API
// deliberately cannot create (arbitrary stage / due_on / retired_at).
func insertLearningItem(t *testing.T, conn *sql.DB, articleID int64, stage int, dueOn string, retired bool) int64 {
	t.Helper()
	var id int64
	require.NoError(t, conn.QueryRow(`
		INSERT INTO learning_items (kind, article_id, concept, question, answer, provider, stage, due_on, retired_at)
		VALUES ('article', $1, 'c', 'q', 'a', 'gemini', $2, $3::date,
		        CASE WHEN $4 THEN now() ELSE NULL END)
		RETURNING id`,
		articleID, stage, dueOn, retired).Scan(&id))
	return id
}

// TestLearningSchema_RealPostgres verifies the Phase 3 §4 migration against
// a real PostgreSQL: idempotency, the learning_items CHECKs, the
// review_logs idempotency key, the books upgrade path (§7.3 の2カラム) and
// the design-note precondition that segments.kind carries no CHECK.
func TestLearningSchema_RealPostgres(t *testing.T) {
	conn := openTestDB(t)
	require.NoError(t, MigrateUp(conn))
	require.NoError(t, MigrateUp(conn), "MigrateUp re-run (idempotency)")
	f := newLearningFixture(t, conn)

	// --- learning_items CHECKs (§4): kind ⇔ FK ---
	_, err := conn.Exec(`
		INSERT INTO learning_items (kind, book_id, concept, question, answer, provider, due_on)
		VALUES ('article', $1, 'c', 'q', 'a', 'gemini', '2026-07-08')`, f.bookID)
	require.Error(t, err, "kind=article without article_id must violate the CHECK")
	_, err = conn.Exec(`
		INSERT INTO learning_items (kind, article_id, book_id, concept, question, answer, provider, due_on)
		VALUES ('book', $1, $2, 'c', 'q', 'a', 'ollama', '2026-07-08')`, f.articleID, f.bookID)
	require.Error(t, err, "kind=book with article_id must violate the CHECK")

	// --- review_logs UNIQUE (item_id, asked_on): 同日 rev の冪等キー ---
	itemID := insertLearningItem(t, conn, f.articleID, 0, "2026-07-07", false)
	_, err = conn.Exec(
		`INSERT INTO review_logs (item_id, episode_id, asked_on) VALUES ($1, $2, '2026-07-07')`,
		itemID, f.episodeID)
	require.NoError(t, err)
	_, err = conn.Exec(
		`INSERT INTO review_logs (item_id, episode_id, asked_on) VALUES ($1, $2, '2026-07-07')`,
		itemID, f.episodeID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "review_logs_item_id_asked_on_key")

	// --- books.review_cursor / review_status: defaults and upgrade path ---
	var cursor int
	var status string
	require.NoError(t, conn.QueryRow(
		`SELECT review_cursor, review_status FROM books WHERE id = $1`, f.bookID).Scan(&cursor, &status))
	assert.Equal(t, 0, cursor)
	assert.Equal(t, "idle", status)

	// Phase 2 database (columns absent) → re-running MigrateUp restores
	// them and existing rows read back the defaults.
	_, err = conn.Exec(`ALTER TABLE books DROP COLUMN review_cursor, DROP COLUMN review_status`)
	require.NoError(t, err)
	require.NoError(t, MigrateUp(conn), "MigrateUp on a Phase 2 books schema")
	require.NoError(t, conn.QueryRow(
		`SELECT review_cursor, review_status FROM books WHERE id = $1`, f.bookID).Scan(&cursor, &status))
	assert.Equal(t, 0, cursor, "re-added column backfills DEFAULT 0")
	assert.Equal(t, "idle", status, "re-added column backfills DEFAULT 'idle'")

	// --- segments.kind precondition (§4 設計メモ): no CHECK, Phase 3
	// kinds insert as-is ---
	var segChecks int
	require.NoError(t, conn.QueryRow(`
		SELECT count(*) FROM pg_constraint c
		JOIN pg_class t ON c.conrelid = t.oid
		WHERE t.relname = 'segments' AND c.contype = 'c'`).Scan(&segChecks))
	assert.Zero(t, segChecks, "segments must carry no CHECK constraint")
	for i, kind := range []string{"quiz", "review", "book_review"} {
		_, err := conn.Exec(
			`INSERT INTO segments (episode_id, position, kind, script) VALUES ($1, $2, $3, 's')`,
			f.episodeID, i+1, kind)
		require.NoError(t, err, "segments.kind=%q must insert without ALTER", kind)
	}
}
