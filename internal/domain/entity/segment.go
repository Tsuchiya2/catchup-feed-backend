package entity

// Segment kinds (§4: segments.kind). The column is bare text — no CHECK
// constraint — and this const block is the single home for the kinds we
// write. 過去の私的エピソードの行には、廃止したコーナーの 'quiz' /
// 'review' / 'book_review' が残っている(D-50)ため、読む側は未知の kind を
// エラーにしないこと。
const (
	SegmentKindIntro = "intro"
	SegmentKindNews  = "news"
	SegmentKindOutro = "outro"
)

// Segment represents one part of an episode script (segments table, §4).
// Script is a first-class asset: the read-aloud text records when and how a
// topic was explained (§4 設計メモ).
type Segment struct {
	ID        int64
	EpisodeID int64
	Position  int
	Kind      string // SegmentKindIntro | SegmentKindNews | SegmentKindOutro
	ArticleID *int64 // set when Kind == SegmentKindNews
	Script    string
}
