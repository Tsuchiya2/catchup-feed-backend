package script_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/repository"
	"catchup-feed/internal/script"
)

// fakeLLM records every prompt and returns scripted responses in order.
type fakeLLM struct {
	prompts   []string
	responses []string
	errAt     int // 1-based call index that fails; 0 = never
	calls     int
}

func (f *fakeLLM) Generate(_ context.Context, prompt string) (string, string, error) {
	f.calls++
	f.prompts = append(f.prompts, prompt)
	if f.errAt != 0 && f.calls == f.errAt {
		return "", "", errors.New("all generate providers failed")
	}
	if len(f.responses) >= f.calls {
		return f.responses[f.calls-1], "gemini", nil
	}
	return fmt.Sprintf("原稿%d", f.calls), "gemini", nil
}

// radioArticles is the two-article fixture: one 開発 corner, one AI corner —
// both slugs are in the D-37 (4) 対応表, so the prompts must carry the spoken
// names only.
func radioArticles() []repository.RadioArticle {
	return []repository.RadioArticle{
		{ID: 10, Title: "Go 1.26 リリース", URL: "https://example.com/go", Category: "dev",
			SourceName: "Go Blog", Summary: "Go 1.26 の要約テキスト。", PublishedAt: day(1)},
		{ID: 20, Title: "新しい推論モデル", URL: "https://example.com/ai", Category: "ai",
			SourceName: "AI News", Summary: "推論モデルの要約テキスト。", PublishedAt: day(2)},
	}
}

func TestGenerator_GenerateEpisode_SegmentStructure(t *testing.T) {
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	segments, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
	require.NoError(t, err)
	require.Len(t, segments, 4, "intro + 2 news + outro")

	assert.Equal(t, entity.SegmentKindIntro, segments[0].Kind)
	assert.Equal(t, 1, segments[0].Position)
	assert.Nil(t, segments[0].ArticleID)

	assert.Equal(t, entity.SegmentKindNews, segments[1].Kind)
	assert.Equal(t, 2, segments[1].Position)
	require.NotNil(t, segments[1].ArticleID)
	assert.Equal(t, int64(10), *segments[1].ArticleID)

	assert.Equal(t, entity.SegmentKindNews, segments[2].Kind)
	require.NotNil(t, segments[2].ArticleID)
	assert.Equal(t, int64(20), *segments[2].ArticleID)

	assert.Equal(t, entity.SegmentKindOutro, segments[3].Kind)
	assert.Equal(t, 4, segments[3].Position)
	assert.Nil(t, segments[3].ArticleID)

	// LLM output is the script verbatim (parse-free design).
	assert.Equal(t, "原稿1", segments[0].Script)
	assert.Equal(t, "原稿2", segments[1].Script)
}

// TestGenerator_PromptContainsSummaryOnly pins C-12: the news prompt embeds
// the summary body (and public metadata: title / source / category) — and
// nothing else article-derived. RadioArticle carries no content field, so
// the article text cannot leak into a cloud prompt by construction.
func TestGenerator_PromptContainsSummaryOnly(t *testing.T) {
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	_, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
	require.NoError(t, err)
	require.Len(t, llm.prompts, 4)

	newsPrompt := llm.prompts[1]
	assert.Contains(t, newsPrompt, "Go 1.26 の要約テキスト。", "summary body must be in the prompt")
	assert.Contains(t, newsPrompt, "Go 1.26 リリース")
	assert.Contains(t, newsPrompt, "Go Blog")
	assert.Contains(t, newsPrompt, "開発", "コーナー名は対応表で変換済み (D-37 (4))")

	// Structural pin: the script input type has no article-content field.
	typ := reflect.TypeOf(repository.RadioArticle{})
	_, hasContent := typ.FieldByName("Content")
	assert.False(t, hasContent,
		"repository.RadioArticle must not carry article content (C-12)")
}

// TestGenerator_NewsLeadReplacesTransition pins D-37 (6): the つなぎ文 is
// gone — no news prompt mentions the previous article — and each segment
// instead carries its fixed corner lead (切替 / 継続).
func TestGenerator_NewsLeadReplacesTransition(t *testing.T) {
	articles := []repository.RadioArticle{
		{ID: 10, Title: "記事A", Category: "ai", SourceName: "AI News", Summary: "要約A"},
		{ID: 20, Title: "記事B", Category: "ai", SourceName: "AI News", Summary: "要約B"},
		{ID: 30, Title: "記事C", Category: "dev", SourceName: "Go Blog", Summary: "要約C"},
	}
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	_, err := gen.GenerateEpisode(context.Background(), day(4), articles)
	require.NoError(t, err)
	require.Len(t, llm.prompts, 5)

	assert.Contains(t, llm.prompts[1], "ここからは、AIのコーナーです。",
		"1本目は intro が導入していないのでコーナー切替の定型句")
	assert.Contains(t, llm.prompts[2], "続いてのニュースです。", "同一コーナーの継続")
	assert.NotContains(t, llm.prompts[2], "ここからは、")
	assert.Contains(t, llm.prompts[3], "ここからは、開発のコーナーです。", "コーナー切替")

	for i, p := range llm.prompts[1:4] {
		assert.NotContains(t, p, "直前のコーナー", "news prompt %d: つなぎ文は廃止 (D-37 (6))", i+1)
		assert.Contains(t, p, "直前に紹介した記事には触れない。",
			"news prompt %d: 前の記事への言及禁止を明示する", i+1)
	}
	assert.NotContains(t, llm.prompts[2], "記事A", "前の記事のタイトルはプロンプトに渡らない")
	assert.NotContains(t, llm.prompts[3], "記事B")
}

func TestGenerator_IntroAndOutroPrompts(t *testing.T) {
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	// 2026-07-05 は日曜日。曜日は Go 側で算出する (D-37 (5)).
	_, err := gen.GenerateEpisode(context.Background(), time.Date(2026, 7, 5, 4, 30, 0, 0, time.UTC), radioArticles())
	require.NoError(t, err)

	intro := llm.prompts[0]
	assert.Contains(t, intro, "7月5日日曜日")
	assert.Contains(t, intro, "おはようございます。キャッチアップフィード、7月5日日曜日の放送です。",
		"オープニング冒頭の定型句が渡っている")
	assert.Contains(t, intro, "それでは、最初のニュースです。", "オープニング末尾の定型句が渡っている")
	assert.Contains(t, intro, "- 開発")
	assert.Contains(t, intro, "- AI")
	assert.Contains(t, intro, "2件")

	outro := llm.prompts[3]
	assert.Contains(t, outro, "7月5日日曜日")
	assert.Contains(t, outro,
		"詳しいリンクは番組情報欄に掲載しています。キャッチアップフィード、また明日お会いしましょう。",
		"クロージング末尾の定型句が渡っている")
	assert.Contains(t, outro, "個別の記事タイトルは挙げない", "D-37 (7): 総括のみ")
	assert.NotContains(t, outro, "Go 1.26 リリース", "outro に記事タイトルは渡らない")
	assert.NotContains(t, outro, "新しい推論モデル")
}

// TestGenerator_PromptsCarryTheProgramFormat pins the D-37 invariants that
// apply to every prompt: the kana program name, the persona/tone rules, the
// ban on volunteered information, and — the regression that started all this —
// no raw category slug and no ASCII program name anywhere.
func TestGenerator_PromptsCarryTheProgramFormat(t *testing.T) {
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	_, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
	require.NoError(t, err)
	require.Len(t, llm.prompts, 4)

	for i, p := range llm.prompts {
		assert.Contains(t, p, "ラジオ番組「キャッチアップフィード」", "prompt %d", i)
		assert.NotContains(t, p, "catchup-feed", "prompt %d: ASCII の番組名は台本に出さない (D-37 (3))", i)
		assert.NotContains(t, p, "パーソナリティです", "prompt %d: 人物ペルソナを与えない (D-37 (1))", i)
		assert.Contains(t, p, "一人称", "prompt %d: 一人称の禁止", i)
		assert.Contains(t, p, "「パーソナリティの〜」", "prompt %d: 名乗りの明示的な禁止", i)
		assert.Contains(t, p, "感嘆符は使わない", "prompt %d: 口調の指定 (D-37 (2))", i)
		assert.Contains(t, p, "時刻・天気・季節の行事は書かない",
			"prompt %d: 渡していない情報への言及禁止 (D-37 (5))", i)
	}

	// 生スラッグは1本もプロンプトに出ない (D-37 (4))。
	for i, p := range llm.prompts {
		for _, slug := range []string{"dev", "ai", "infra", "security", "community"} {
			assert.NotContains(t, p, "「"+slug+"」", "prompt %d: 生スラッグ %q", i, slug)
			assert.NotContains(t, p, "- "+slug, "prompt %d: 生スラッグ %q", i, slug)
		}
	}
}

// TestGenerator_UnknownCategoryFallsBackToSlug documents the decided behaviour
// for a category the 対応表 does not know (see format.go cornerName): the slug
// is spoken as-is rather than collapsed into a generic name, and the generator
// WARNs so the table gets a new row.
func TestGenerator_UnknownCategoryFallsBackToSlug(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, logger)

	articles := []repository.RadioArticle{
		{ID: 1, Title: "記事X", Category: "product", SourceName: "Src", Summary: "要約X"},
	}
	_, err := gen.GenerateEpisode(context.Background(), day(4), articles)
	require.NoError(t, err, "未知カテゴリで放送を止めない (§8)")

	assert.Contains(t, llm.prompts[1], "ここからは、productのコーナーです。")
	assert.Contains(t, buf.String(), "unknown source category")
	assert.Contains(t, buf.String(), "product")
}

// TestGenerator_NewsPromptKeepsTheLengthSpec pins D-37 (8): 尺の指定は今回
// 変更しない。実測とのズレは別課題。
func TestGenerator_NewsPromptKeepsTheLengthSpec(t *testing.T) {
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	_, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
	require.NoError(t, err)
	assert.Contains(t, llm.prompts[1], "300〜500文字程度")
}

func TestGenerator_Errors(t *testing.T) {
	tests := []struct {
		name    string
		llm     *fakeLLM
		wantSub string
	}{
		{name: "intro generation fails", llm: &fakeLLM{errAt: 1}, wantSub: "intro segment"},
		{name: "news generation fails", llm: &fakeLLM{errAt: 2}, wantSub: "news segment"},
		{name: "outro generation fails", llm: &fakeLLM{errAt: 4}, wantSub: "outro segment"},
		{name: "empty script is an error", llm: &fakeLLM{responses: []string{"   "}}, wantSub: "empty script"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gen := script.NewGenerator(tt.llm, nil)
			segments, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantSub)
			assert.Nil(t, segments)
		})
	}
}

func TestGenerator_NoArticles(t *testing.T) {
	gen := script.NewGenerator(&fakeLLM{}, nil)
	_, err := gen.GenerateEpisode(context.Background(), day(4), nil)
	assert.Error(t, err)
}

// TestGenerator_OutroPromptGolden pins the full outro prompt. The golden string
// predates D-50: it is the prompt the quiz-less days rendered while the
// learning section still existed, so equality here means the removal changed
// nothing in the outro's instructions. A golden string, not Contains: any
// drift in the shared template shows up here first.
func TestGenerator_OutroPromptGolden(t *testing.T) {
	llm := &fakeLLM{}
	gen := script.NewGenerator(llm, nil)

	_, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
	require.NoError(t, err)
	require.Len(t, llm.prompts, 4)

	assert.Equal(t, goldenOutroPrompt, llm.prompts[3])
}

// goldenOutroPrompt is the outro prompt for day(4) (2026-07-04、土曜日) and
// radioArticles().
const goldenOutroPrompt = `あなたはラジオ番組「キャッチアップフィード」の放送原稿を書く担当です。次の番組ルールに必ず従ってください。
- 番組そのものが語る形で書く。一人称(私・わたし・僕・我々など)を使わない。
- 名乗りは番組名だけにする。「パーソナリティの〜」「お送りするのは〜」のように人物として名乗る文は書かない。人物名や肩書きを作らない。名前の伏せ字や記入欄を残さない。
- 落ち着いたアナウンサー調のですます調で書く。感嘆符は使わない。過度な煽りや呼びかけをしない。
- 番組名は必ず「キャッチアップフィード」と書く。英字表記や略称を使わない。
- このプロンプトに書かれていない情報に触れない。時刻・天気・季節の行事は書かない。日付と曜日はこのプロンプトが渡したものだけを使う。
- 出力は読み上げ原稿の本文のみ。見出し・箇条書き・記号・注釈・前置き・URL は書かない。
- 音声合成でそのまま読み上げるため、英数字の羅列を避け、自然な日本語にする。

7月4日土曜日放送分のクロージング原稿を書いてください。

今日は2件の記事を、次のコーナーでお届けしました:
- 開発
- AI

条件:
- 今日の放送全体を短く振り返る。個別の記事タイトルは挙げない。
- 最後は次の一文をそのまま書いて締める: 詳しいリンクは番組情報欄に掲載しています。キャッチアップフィード、また明日お会いしましょう。
- 全体で100文字程度にする。
`

// TestGenerator_SanitizesSegmentScripts pins the D-41 改訂 placement: 生成した
// セグメント台本は GenerateEpisode が返す時点で既にサニタイズ済みである。
// TTS も segments テーブルもこの文字列しか見ないため、音声と DB は一致する。
func TestGenerator_SanitizesSegmentScripts(t *testing.T) {
	// 2026-09-25 の -dry-run で gpt-oss が実際に出した逸脱そのもの。
	const hashSentence = "例として activesupport‑7.2.4.gem のハッシュは b97027b31e111 となっています。"
	llm := &fakeLLM{responses: []string{
		"おはようございます。" + hashSentence,
		"CI/CD（継続的インテグレーション／デリバリー）の話題です。",
		"SHA‑256 の話題です。",
		"アウトロ本文。" + hashSentence,
	}}
	gen := script.NewGenerator(llm, nil)

	segments, err := gen.GenerateEpisode(context.Background(), day(4), radioArticles())
	require.NoError(t, err)
	require.Len(t, segments, 4)

	assert.Equal(t, "おはようございます。", segments[0].Script, "ハッシュを含む文だけが落ちる")
	assert.Equal(t, "CI/CD、継続的インテグレーション、デリバリーの話題です。", segments[1].Script,
		"N-4: 閉じ括弧の直後が助詞なら読点を出さない")
	assert.Equal(t, "SHA-256 の話題です。", segments[2].Script, "U+2011 は正規化、SHA-256 は残す")
	assert.Equal(t, "アウトロ本文。", segments[3].Script)

	for _, seg := range segments {
		assert.NotContains(t, seg.Script, "‑", "異体ハイフンが音声に残らない")
		assert.NotContains(t, seg.Script, "b97027b31e111", "ハッシュが音声に残らない")
	}
}
