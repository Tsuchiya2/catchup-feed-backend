package main

import (
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
)

// TestSetupJobsConsumer_Kinds pins the claim scope of the Pi worker. The
// consumer claims and sweeps only registered kinds, so Mac 側の transcribe も
// 廃止済みの kind(book_ingest、D-50。本番の行は削除済み)も、DB にあっても
// 触られず、失敗にもならない。
func TestSetupJobsConsumer_Kinds(t *testing.T) {
	// 廃止済み(D-50)の変数が .env に残っていても組み立てられること。
	t.Setenv("PRIVATE_FEED_ADDR", "0.0.0.0:0")
	t.Setenv("FEED_PRIVATE_BASE_URL", "http://private.example.com")

	database, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })

	consumer := setupJobsConsumer(slog.New(slog.DiscardHandler), database)

	assert.ElementsMatch(t, []string{
		entity.JobKindRegenerateFeed, entity.JobKindNotifyEpisode,
		entity.JobKindNotifyError, entity.JobKindCleanupOldMedia,
	}, slices.Collect(maps.Keys(consumer.Handlers)))
}
