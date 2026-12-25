package feed

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLoadConfig_Defaults(t *testing.T) {
	for _, key := range []string{
		"FEED_PUBLIC_BASE_URL", "FEED_AUDIO_DIR",
		"FEED_CHANNEL_TITLE", "FEED_CHANNEL_DESCRIPTION", "FEED_MAX_ITEMS",
	} {
		t.Setenv(key, "")
	}

	cfg := LoadConfig()

	assert.Equal(t, DefaultPublicBaseURL, cfg.PublicBaseURL)
	assert.Equal(t, DefaultAudioDir, cfg.AudioDir)
	assert.Equal(t, DefaultChannelTitle, cfg.ChannelTitle)
	assert.Equal(t, DefaultMaxItems, cfg.MaxItems)
}

func TestLoadConfig_Overrides(t *testing.T) {
	t.Setenv("FEED_PUBLIC_BASE_URL", "https://radio.example.com/")
	t.Setenv("FEED_AUDIO_DIR", "/data/episodes")
	t.Setenv("FEED_CHANNEL_TITLE", "my show")
	t.Setenv("FEED_CHANNEL_DESCRIPTION", "desc")
	t.Setenv("FEED_MAX_ITEMS", "5")

	cfg := LoadConfig()

	assert.Equal(t, "https://radio.example.com", cfg.PublicBaseURL, "trailing slash is trimmed")
	assert.Equal(t, "/data/episodes", cfg.AudioDir)
	assert.Equal(t, "my show", cfg.ChannelTitle)
	assert.Equal(t, "desc", cfg.ChannelDescription)
	assert.Equal(t, 5, cfg.MaxItems)
}

func TestLoadConfig_InvalidMaxItemsFallsBack(t *testing.T) {
	t.Setenv("FEED_MAX_ITEMS", "not-a-number")
	assert.Equal(t, DefaultMaxItems, LoadConfig().MaxItems)

	t.Setenv("FEED_MAX_ITEMS", "0")
	assert.Equal(t, DefaultMaxItems, LoadConfig().MaxItems)
}
