package script

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/repository"
)

// LLM is the text generator behind the script. It is satisfied by
// summarizer.Chain (D-3: 台本は要約と同一の Gemini→Groq→Ollama 連鎖).
// The second return value is the winning provider name (observability, §8).
type LLM interface {
	Generate(ctx context.Context, prompt string) (text string, provider string, err error)
}

// Generator turns planned articles into read-aloud segments (§6-2). One LLM
// call per segment (intro / each news corner / outro) keeps the output
// parse-free: whatever a provider returns is the script verbatim, so the
// Ollama fallback needs no structured-output discipline.
type Generator struct {
	llm    LLM
	logger *slog.Logger
}

// NewGenerator creates a Generator; a nil logger falls back to slog.Default().
//
// 番組名は引数に取らない: 台本に出る番組名は format.go の spokenShowName に
// 固定されており、RADIO_SHOW_NAME(ASCII、エピソードタイトルと ID3 用)を
// プロンプトへ流し込む経路をここで断っている (D-37 (3))。
func NewGenerator(llm LLM, logger *slog.Logger) *Generator {
	if logger == nil {
		logger = slog.Default()
	}
	return &Generator{llm: llm, logger: logger}
}

// GenerateEpisode produces the ordered segments for one episode: intro,
// one news segment per featured article (each opened by the fixed corner
// 定型句 — D-37 (6): つなぎ文は廃止), and outro. Positions are 1-based. Any
// LLM failure aborts the whole episode (§8: 縮退はエピソード単位 — 当日スキップ).
func (g *Generator) GenerateEpisode(ctx context.Context, date time.Time, articles []repository.RadioArticle) ([]*entity.Segment, error) {
	if len(articles) == 0 {
		return nil, fmt.Errorf("script: no articles to script")
	}

	g.warnUnknownCorners(ctx, articles)

	dateStr := spokenDate(date)
	cornerList := cornerNames(articles)
	segments := make([]*entity.Segment, 0, len(articles)+2)

	introPrompt, err := renderPrompt("intro.tmpl", introData{
		Date:         dateStr,
		Corners:      cornerList,
		ArticleCount: len(articles),
		Lead:         openingLead(date),
		Handoff:      openingHandoff,
	})
	if err != nil {
		return nil, err
	}
	introScript, err := g.generate(ctx, entity.SegmentKindIntro, introPrompt)
	if err != nil {
		return nil, err
	}
	segments = append(segments, &entity.Segment{
		Position: 1,
		Kind:     entity.SegmentKindIntro,
		Script:   introScript,
	})

	for i, article := range articles {
		corner := cornerName(article.Category)
		newsPrompt, err := renderPrompt("news.tmpl", newsData{
			Corner:   corner,
			Source:   article.SourceName,
			Title:    article.Title,
			Summary:  article.Summary, // C-12: 要約のみ。原文は渡らない
			Lead:     newsLead(articles, i, corner),
			Position: i + 1,
			Total:    len(articles),
		})
		if err != nil {
			return nil, err
		}
		newsScript, err := g.generate(ctx, entity.SegmentKindNews, newsPrompt)
		if err != nil {
			return nil, fmt.Errorf("article %d (%s): %w", article.ID, article.Title, err)
		}
		articleID := article.ID
		segments = append(segments, &entity.Segment{
			Position:  i + 2,
			Kind:      entity.SegmentKindNews,
			ArticleID: &articleID,
			Script:    newsScript,
		})
	}

	outroPrompt, err := renderPrompt("outro.tmpl", outroData{
		Date:         dateStr,
		Corners:      cornerList,
		ArticleCount: len(articles),
		SignOff:      closingSignOff,
	})
	if err != nil {
		return nil, err
	}
	outroScript, err := g.generate(ctx, entity.SegmentKindOutro, outroPrompt)
	if err != nil {
		return nil, err
	}
	segments = append(segments, &entity.Segment{
		Position: len(articles) + 2,
		Kind:     entity.SegmentKindOutro,
		Script:   outroScript,
	})

	return segments, nil
}

// warnUnknownCorners logs the category slugs missing from the spoken-name
// table (D-37 (4)). Unknown slugs fall through to the raw slug — i.e. ASCII
// reaches the TTS — so this WARN is the signal to add a row to
// cornerNameBySlug. Deliberately not an error: a source category added from
// the dashboard must never take the broadcast down (§8).
func (g *Generator) warnUnknownCorners(ctx context.Context, articles []repository.RadioArticle) {
	seen := make(map[string]bool, len(articles))
	for _, a := range articles {
		if isKnownCorner(a.Category) || seen[a.Category] {
			continue
		}
		seen[a.Category] = true
		g.logger.WarnContext(ctx, "unknown source category, corner name falls back to the raw slug (D-37 (4): 対応表に追記が必要)",
			slog.String("category", a.Category))
	}
}

func (g *Generator) generate(ctx context.Context, kind, prompt string) (string, error) {
	text, provider, err := g.llm.Generate(ctx, prompt)
	if err != nil {
		return "", fmt.Errorf("script: generate %s segment: %w", kind, err)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("script: generate %s segment: empty script", kind)
	}
	// D-41 改訂: 生成直後に1回だけサニタイズする。ここから先は TTS も
	// segments テーブルもこの文字列しか見ないので、音声と DB が構造的に
	// 一致する。
	text = sanitizeSegmentScript(ctx, g.logger, kind, text)
	g.logger.InfoContext(ctx, "segment script generated",
		slog.String("kind", kind),
		slog.String("provider", provider),
		slog.Int("script_chars", len([]rune(text))))
	return text, nil
}
