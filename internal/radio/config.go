// Package radio orchestrates the nightly episode batch (§6): article
// selection -> script generation -> VOICEVOX synthesis -> ffmpeg encoding ->
// transfer to the Pi -> DB registration -> job enqueue. It runs on the Mac
// and talks to the Pi only through PostgreSQL and rsync (C-4).
package radio

import (
	"fmt"
	"log/slog"
	"time"

	pkgconfig "catchup-feed/pkg/config"
)

const (
	// defaultMaxArticles is the on-air article cap (§6-1: 上限 N 件、
	// 初期値 8。超過分はショーノートにリンクのみ).
	defaultMaxArticles = 8

	// defaultShowName is the program name used in episode titles and ID3
	// tags — NOT in the script. 台本に出る読み上げ用の番組名は
	// script.spokenShowName(「キャッチアップフィード」)に固定されており、
	// この値とは連動しない (D-37 (3): ASCII を TTS に渡さない / エピソード
	// タイトルは過去回との連続性を優先)。番組を改名するときは
	// RADIO_SHOW_NAME と internal/script/format.go の両方を直すこと。
	defaultShowName = "catchup-feed"

	// defaultTimezone anchors the broadcast day (§3.3: 04:30 JST).
	defaultTimezone = "Asia/Tokyo"

	// defaultEpisodesDir matches the compose volume layout on the Pi.
	defaultEpisodesDir = "/data/episodes"

	// defaultRunTimeout bounds one whole batch run. One episode is minutes
	// of LLM + TTS + encoding work; an hour is a generous ceiling that
	// still guarantees the batch cannot wedge. Ollama-only degraded runs
	// may legitimately need more — override with RADIO_TIMEOUT.
	defaultRunTimeout = time.Hour

	// defaultOllamaTimeout is the per-request timeout of radio's Ollama
	// calls, deliberately its own env — NOT the summary chain's
	// SUMMARIZER_TIMEOUT (D-46 (2)).
	//
	// SUMMARIZER_TIMEOUT(既定60秒)は Pi の worker が1時間ごとに何十本も
	// 回す要約に合わせた値で、そこでは「遅い記事は次回に持ち越す」のが
	// 正しい縮退である。radio の Ollama 段はクラウド2段が落ちた日の
	// 最終防衛線で、ここで諦めると当日は欠番になる — 持ち越し先がない。
	// 2026-09-25 の欠番は台本1本が 60.002秒 で context deadline exceeded
	// になったもの(D-46)。
	//
	// 既定 240秒の根拠: M3 Mac の qwen2.5:7b は約2,500文字の
	// プロンプト(D-46 (1) 当時の最長)を、コールドスタート(モデルのロード込み)でも
	// 数十秒〜2分程度で返す。4分はその倍以上の余裕をとった値。
	//
	// **ただし全段 Ollama の日は RADIO_TIMEOUT の側が先に効き得る**(2026-09-25
	// レビュー指摘)。1ランの LLM 呼び出しは intro + ニュース8本 + アウトロ =
	// 10回あり、最悪 10 × 4分 = 40分。ここに VOICEVOX 合成・ffmpeg・rsync も
	// 同じ RADIO_TIMEOUT(既定1時間)の中で走るため、**クラウド2段が同時に
	// 落ちた日は 1時間に収まらず、ランごと打ち切られて欠番になり得る**。
	// この env を上げるときは RADIO_TIMEOUT も一緒に見直すこと(全段 Ollama を
	// 本当に完走させたい運用なら 1h30m〜2h が目安。launchd 04:30 起動に対して
	// 配信は朝なので、長く取っても実害はない)。radio-run.sh の事前ウォーム
	// (D-46 (2))はこの合計時間を縮めるための仕掛けでもある。
	defaultOllamaTimeout = 240 * time.Second
)

// Config holds the radio batch settings.
type Config struct {
	// ShowName is the program name for episode titles and ID3 tags
	// (RADIO_SHOW_NAME). 台本には渡らない — 読み上げ用の番組名は
	// internal/script/format.go 側の固定値 (D-37 (3), defaultShowName 参照)。
	ShowName string
	// MaxArticles caps on-air articles per episode (RADIO_MAX_ARTICLES).
	MaxArticles int
	// Location anchors the broadcast day for titles and rev counting
	// (RADIO_TIMEZONE).
	Location *time.Location
	// EpisodesDir is the Pi-local episodes directory recorded in
	// episodes.audio_path (RADIO_EPISODES_DIR). In local mode (no rsync
	// destination) the mp3 is copied there directly.
	EpisodesDir string
	// RsyncDest is the rsync target, e.g. "pi@pi.tailnet:/data/episodes"
	// (RADIO_RSYNC_DEST). Empty selects local mode (開発・単一ホスト運用).
	RsyncDest string
	// RsyncPath is the rsync binary (RADIO_RSYNC_PATH).
	RsyncPath string
	// Timeout bounds one whole batch run (RADIO_TIMEOUT).
	Timeout time.Duration
	// OllamaTimeout is the per-request timeout of the script chain's Ollama
	// stage (RADIO_OLLAMA_TIMEOUT, D-46 (2)). It deliberately overrides
	// SUMMARIZER_TIMEOUT for this binary only: see defaultOllamaTimeout.
	OllamaTimeout time.Duration
}

// LoadConfig reads the radio batch settings from environment variables:
//
//   - RADIO_SHOW_NAME: program name for episode titles / ID3 (default
//     "catchup-feed"; 読み上げ名は連動しない — D-37 (3))
//   - RADIO_MAX_ARTICLES: on-air article cap (default 8, §6-1)
//   - RADIO_TIMEZONE: broadcast-day timezone (default Asia/Tokyo)
//   - RADIO_EPISODES_DIR: Pi-local episodes dir for audio_path (default /data/episodes)
//   - RADIO_RSYNC_DEST: rsync destination; empty = copy locally into RADIO_EPISODES_DIR
//   - RADIO_RSYNC_PATH: rsync binary (default "rsync")
//   - RADIO_TIMEOUT: whole-run timeout as a Go duration (default 1h)
//   - RADIO_OLLAMA_TIMEOUT: radio の Ollama 呼び出しのタイムアウト、Go
//     duration (default 240s, D-46 (2))。要約連鎖の SUMMARIZER_TIMEOUT
//     とは独立
func LoadConfig(logger *slog.Logger) (Config, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cfg := Config{
		ShowName:      pkgconfig.GetEnvString("RADIO_SHOW_NAME", defaultShowName),
		MaxArticles:   pkgconfig.GetEnvInt("RADIO_MAX_ARTICLES", defaultMaxArticles),
		EpisodesDir:   pkgconfig.GetEnvString("RADIO_EPISODES_DIR", defaultEpisodesDir),
		RsyncDest:     pkgconfig.GetEnvString("RADIO_RSYNC_DEST", ""),
		RsyncPath:     pkgconfig.GetEnvString("RADIO_RSYNC_PATH", "rsync"),
		Timeout:       pkgconfig.GetEnvDuration("RADIO_TIMEOUT", defaultRunTimeout),
		OllamaTimeout: pkgconfig.GetEnvDuration("RADIO_OLLAMA_TIMEOUT", defaultOllamaTimeout),
	}
	if cfg.Timeout <= 0 {
		logger.Warn("RADIO_TIMEOUT must be positive, using default",
			slog.Duration("value", cfg.Timeout), slog.Duration("default", defaultRunTimeout))
		cfg.Timeout = defaultRunTimeout
	}
	if cfg.MaxArticles <= 0 {
		logger.Warn("RADIO_MAX_ARTICLES must be positive, using default",
			slog.Int("value", cfg.MaxArticles), slog.Int("default", defaultMaxArticles))
		cfg.MaxArticles = defaultMaxArticles
	}
	if cfg.OllamaTimeout <= 0 {
		logger.Warn("RADIO_OLLAMA_TIMEOUT must be positive, using default",
			slog.Duration("value", cfg.OllamaTimeout), slog.Duration("default", defaultOllamaTimeout))
		cfg.OllamaTimeout = defaultOllamaTimeout
	}

	tz := pkgconfig.GetEnvString("RADIO_TIMEZONE", defaultTimezone)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Config{}, fmt.Errorf("radio: invalid RADIO_TIMEZONE %q: %w", tz, err)
	}
	cfg.Location = loc
	return cfg, nil
}
