// Package feed serves the podcast feeds (§5): RSS 2.0 generation, the
// URL-embedded token verification middleware (C-6, D-5) and Range-capable
// mp3 delivery via http.ServeContent (C-10).
//
// 配信は公開フィード1本(D-50): /feeds/{token}/... を Cloudflare Tunnel
// 経由で公開し、feed_tokens によるトークン検証をリクエスト毎に行う。
package feed

import (
	"os"
	"strconv"
	"strings"
)

// Defaults for the feed configuration. The public base URL is the D-6
// decision (radio.catchup-feed.com); everything else is a right-sized
// single-user default overridable via environment variables.
const (
	DefaultPublicBaseURL      = "https://radio.catchup-feed.com"
	DefaultAudioDir           = "episodes"
	DefaultChannelTitle       = "catchup-feed radio"
	DefaultChannelDescription = "毎朝の技術ニュースラジオ"
	DefaultMaxItems           = 30
)

// Config holds the feed delivery settings, loaded from environment
// variables (ffmpeg/rsync paths live in the radio batch config, not here).
type Config struct {
	// PublicBaseURL is the origin used to build public feed and enclosure
	// URLs, e.g. https://radio.catchup-feed.com (D-6). Enclosure URLs are
	// generated under the same token path (C-9).
	PublicBaseURL string
	// AudioDir is the base directory holding episode mp3 files. Audio
	// paths from the DB are only served when they resolve inside this
	// directory (path traversal guard).
	AudioDir string
	// ChannelTitle / ChannelDescription describe the RSS channel.
	ChannelTitle       string
	ChannelDescription string
	// MaxItems caps the number of items in a generated feed.
	MaxItems int
}

// LoadConfig reads the feed configuration from the environment, applying
// defaults for anything unset.
func LoadConfig() Config {
	cfg := Config{
		PublicBaseURL:      envOr("FEED_PUBLIC_BASE_URL", DefaultPublicBaseURL),
		AudioDir:           envOr("FEED_AUDIO_DIR", DefaultAudioDir),
		ChannelTitle:       envOr("FEED_CHANNEL_TITLE", DefaultChannelTitle),
		ChannelDescription: envOr("FEED_CHANNEL_DESCRIPTION", DefaultChannelDescription),
		MaxItems:           DefaultMaxItems,
	}
	if v := os.Getenv("FEED_MAX_ITEMS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.MaxItems = n
		}
	}
	cfg.PublicBaseURL = strings.TrimSuffix(cfg.PublicBaseURL, "/")
	return cfg
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
