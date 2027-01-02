// Package db provides database connection management and schema migration.
//
// Migration style is inherited from the old system: idempotent SQL
// (CREATE ... IF NOT EXISTS) executed at process startup. The schema below
// is the pulse Phase 1 data model, transcribed verbatim from the design
// document §4 (docs/pulse-phase1-design.md). There is no compatibility
// path from the old catchup-feed schema: the old DB is not migrated (§9,
// source definitions are ported via the seed file only).
package db

import (
	"database/sql"
	_ "embed"
	"fmt"
)

//go:embed seeds/sources.sql
var seedSourcesSQL string

// createTableStatements is the §4 schema, one statement per table, in
// dependency order.
var createTableStatements = []string{
	// ===== コンテンツ系(既存概念の継承)=====
	`CREATE TABLE IF NOT EXISTS sources (
    id            bigserial PRIMARY KEY,
    name          text NOT NULL,
    feed_url      text NOT NULL UNIQUE,
    category      text NOT NULL,            -- 台本のコーナー分けに使用
    lang          text NOT NULL DEFAULT 'en',
    kind          text NOT NULL DEFAULT 'rss'
                  CONSTRAINT sources_kind_check
                  CHECK (kind IN ('rss', 'youtube', 'podcast', 'newsletter')),  -- Phase 2 §4 + newsletter
    active        boolean NOT NULL DEFAULT true,
    created_at    timestamptz NOT NULL DEFAULT now(),
    deleted_at    timestamptz               -- NULL = 未削除。記事が FK 参照するため削除は論理削除
)`,
	`CREATE TABLE IF NOT EXISTS articles (
    id            bigserial PRIMARY KEY,
    source_id     bigint NOT NULL REFERENCES sources,
    url           text NOT NULL UNIQUE,
    title         text NOT NULL,
    content       text,                     -- go-readability 抽出全文
    published_at  timestamptz,
    crawled_at    timestamptz NOT NULL DEFAULT now()
)`,
	`CREATE TABLE IF NOT EXISTS summaries (
    article_id    bigint PRIMARY KEY REFERENCES articles,
    body          text NOT NULL,            -- 日本語要約
    provider      text NOT NULL,            -- gemini / groq / ollama(フォールバック観測用)
    created_at    timestamptz NOT NULL DEFAULT now()
)`,
	// ===== ラジオ系(新規)=====
	`CREATE TABLE IF NOT EXISTS episodes (
    id            bigserial PRIMARY KEY,
    feed_kind     text NOT NULL,            -- 'public' | 'private'
    title         text NOT NULL,
    show_notes    text NOT NULL,            -- 記事リンク集。通知にも流用
    audio_path    text NOT NULL,            -- Pi ローカルパス
    audio_bytes   bigint NOT NULL,
    duration_sec  int NOT NULL,
    published_at  timestamptz NOT NULL DEFAULT now()
)`,
	`CREATE TABLE IF NOT EXISTS segments (
    id            bigserial PRIMARY KEY,
    episode_id    bigint NOT NULL REFERENCES episodes,
    position      int NOT NULL,
    kind          text NOT NULL,            -- 'intro'|'news'|'outro'(過去の私的版の行には廃止した kind も残る、D-50)
    article_id    bigint REFERENCES articles,  -- news のとき
    script        text NOT NULL,            -- 読み上げ原稿(検索・振り返り資産)
    UNIQUE (episode_id, position)
)`,
	// ===== 配信・購読系(新規)=====
	`CREATE TABLE IF NOT EXISTS subscribers (
    id             bigserial PRIMARY KEY,
    name           text NOT NULL,
    note           text,                    -- 期待するフィードバックの種類など
    email          text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    deactivated_at timestamptz              -- NULL = アクティブ
)`,
	// viewers: 友人向け閲覧専用アカウント(D-27)。subscribers(ポッドキャスト
	// の視聴コントロール)とは別エンティティ — こちらは Web ダッシュボードへの
	// アクセスコントロール。無効化は論理(deactivated_at)、削除は物理。
	// CREATE TABLE IF NOT EXISTS なので既存 DB への追加マイグレーションとして安全。
	`CREATE TABLE IF NOT EXISTS viewers (
    id             bigserial PRIMARY KEY,
    name           text NOT NULL,
    email          text NOT NULL UNIQUE,
    password_hash  text NOT NULL,            -- bcrypt(admin が作成時に設定)
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    deactivated_at timestamptz               -- NULL = アクティブ
)`,
	`CREATE TABLE IF NOT EXISTS feed_tokens (
    id            bigserial PRIMARY KEY,
    subscriber_id bigint NOT NULL REFERENCES subscribers,
    token_hash    text NOT NULL UNIQUE,     -- 32byte 乱数(base64url)の SHA-256 hex。平文は発行時のみ表示(D-5)
    created_at    timestamptz NOT NULL DEFAULT now(),
    revoked_at    timestamptz               -- NULL = 有効
)`,
	`CREATE TABLE IF NOT EXISTS feed_access_logs (
    id            bigserial PRIMARY KEY,
    token_id      bigint NOT NULL REFERENCES feed_tokens,
    episode_id    bigint REFERENCES episodes,  -- NULL = feed.xml 取得
    user_agent    text,
    accessed_at   timestamptz NOT NULL DEFAULT now()
)`,
	// ===== ジョブ連携(worker/radio 間)=====
	`CREATE TABLE IF NOT EXISTS jobs (
    id            bigserial PRIMARY KEY,
    kind          text NOT NULL,            -- 'regenerate_feed' | 'notify_episode' など
    payload       jsonb NOT NULL DEFAULT '{}',
    status        text NOT NULL DEFAULT 'pending',  -- pending|running|done|failed
    attempts      int NOT NULL DEFAULT 0,
    last_error    text,
    run_after     timestamptz NOT NULL DEFAULT now(),
    created_at    timestamptz NOT NULL DEFAULT now()
)`,
}

// alterTableStatements upgrade a database created by an earlier schema
// version (CREATE TABLE IF NOT EXISTS is a no-op on existing tables, so
// column additions need explicit idempotent ALTERs). Executed after the
// CREATE TABLEs, before the indexes.
//
//   - sources.kind (Phase 2 §4): the constant DEFAULT 'rss' is recorded in
//     the catalog only (PostgreSQL 11+ ADD COLUMN with a constant default
//     does not rewrite the table); existing Phase 1 rows simply read back
//     'rss', keeping them fully compatible. The CHECK constraint is
//     (re)installed by a single ALTER TABLE that combines DROP CONSTRAINT
//     IF EXISTS with ADD CONSTRAINT: PostgreSQL has no ADD CONSTRAINT IF
//     NOT EXISTS, and the combined statement is idempotent, atomic (no
//     window where the constraint is absent), and upgrades databases whose
//     constraint predates the 'newsletter' kind (稼働中の Pi DB がこの経路
//     を通る). Swapping a CHECK constraint touches the catalog only —
//     sources / articles / summaries rows are untouched; the ADD
//     revalidates the existing rows, all of which satisfy the widened
//     value list.
//   - sources.deleted_at: ソース削除の論理削除化。articles が sources を FK
//     参照するため物理 DELETE は記事を持つソースで制約違反(500)になる。
//     削除は deleted_at を立てるだけにし、読み取り経路が deleted_at IS NULL
//     で除外する(source_repo.go)。
var alterTableStatements = []string{
	`ALTER TABLE sources ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'rss'`,
	`ALTER TABLE sources
    DROP CONSTRAINT IF EXISTS sources_kind_check,
    ADD CONSTRAINT sources_kind_check
        CHECK (kind IN ('rss', 'youtube', 'podcast', 'newsletter'))`,
	`ALTER TABLE sources ADD COLUMN IF NOT EXISTS deleted_at timestamptz`,
}

// createIndexStatements are implementation-need indexes beyond §4 (which
// only specifies constraints). Kept deliberately small — single-user scale:
//   - idx_articles_published_at: every article listing / radio article
//     selection orders by published_at DESC.
//   - idx_articles_source_id: FK join sources<->articles used by all
//     "with source" queries.
//   - idx_jobs_pending: partial index backing the ClaimNext polling query
//     (WHERE status='pending' AND run_after <= now()).
//   - idx_feed_access_logs_token_id: per-friend access aggregation on the
//     only table expected to grow unbounded.
var createIndexStatements = []string{
	`CREATE INDEX IF NOT EXISTS idx_articles_published_at ON articles (published_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_articles_source_id ON articles (source_id)`,
	`CREATE INDEX IF NOT EXISTS idx_jobs_pending ON jobs (run_after) WHERE status = 'pending'`,
	`CREATE INDEX IF NOT EXISTS idx_feed_access_logs_token_id ON feed_access_logs (token_id)`,
}

// MigrateUp applies the pulse schema (Phase 1 §4 + the later additions noted
// above). It is idempotent and safe to run at every process startup.
//
// 書籍・学習ループの4テーブルと vector 拡張は D-50 で廃止し、本番からも手動で
// 削除済み。ここでは作らない(作れば再起動で復活する)。古いバックアップを
// 戻した DB に存在していても触れない: 起動しただけでデータが消えないよう、
// DROP はここに書かない。
func MigrateUp(db *sql.DB) error {
	for _, stmt := range createTableStatements {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	for _, stmt := range alterTableStatements {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	for _, stmt := range createIndexStatements {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	// ソース定義の手動移植(§9)。初回セットアップ(sources が0行)のとき
	// のみ投入する。かつては毎起動時に無条件実行していたため、ダッシュ
	// ボードで削除したソース(当時は物理削除で行が消えており ON CONFLICT
	// が効かない)が再起動のたびに復活していた。論理削除行も1行と数える
	// ので、運用中の DB にシードが再投入されることはない。ON CONFLICT
	// DO NOTHING はシード内の重複に対する保険として残す。
	var sourceCount int
	if err := db.QueryRow(`SELECT count(*) FROM sources`).Scan(&sourceCount); err != nil {
		return fmt.Errorf("count sources before seeding: %w", err)
	}
	if sourceCount == 0 {
		if _, err := db.Exec(seedSourcesSQL); err != nil {
			return err
		}
	}
	return nil
}
