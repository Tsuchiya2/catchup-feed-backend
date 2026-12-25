package entity

import "time"

// Episode feed kinds (§4: episodes.feed_kind). 新しく書くのは常に
// FeedKindPublic(D-50: 私的配信は廃止)。FeedKindPrivate は過去の私的
// エピソードの行を表す値としてだけ残す — 公開経路に出さないことの確認に使う。
const (
	FeedKindPublic  = "public"
	FeedKindPrivate = "private"
)

// Episode represents one generated radio episode (episodes table, §4).
// The mp3 lives on the filesystem; the DB stores only the local path and
// byte size (C-10) so the server can serve it with http.ServeContent.
type Episode struct {
	ID          int64
	FeedKind    string // FeedKindPublic | FeedKindPrivate
	Title       string
	ShowNotes   string // 記事リンク集。通知にも流用
	AudioPath   string // Pi ローカルパス
	AudioBytes  int64
	DurationSec int
	PublishedAt time.Time
}
