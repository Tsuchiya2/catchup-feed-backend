package radio_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/radio"
	"catchup-feed/internal/tts"
)

// ---- helpers ----

// captureLogs attaches a buffer-backed logger so the §8 degradation warning
// can be asserted rather than assumed.
func captureLogs(p *radio.Pipeline) *bytes.Buffer {
	var buf bytes.Buffer
	p.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &buf
}

// assertJingleWrapped checks the concat list opens with the opening jingle
// and closes with the ending one (§6-4).
func assertJingleWrapped(t *testing.T, wavs []string) {
	t.Helper()
	require.GreaterOrEqual(t, len(wavs), 2)
	assert.Equal(t, "jingle_opening.wav", filepath.Base(wavs[0]), "先頭はオープニング")
	assert.Equal(t, "jingle_ending.wav", filepath.Base(wavs[len(wavs)-1]), "末尾はエンディング")
}

// assertNoJingle checks the concat list carries no jingle at all (縮退時).
func assertNoJingle(t *testing.T, wavs []string) {
	t.Helper()
	for _, w := range wavs {
		assert.NotContains(t, filepath.Base(w), "jingle",
			"ジングルのデコードに失敗した run では concat に一切現れない")
	}
}

// publicSpeechSec is the TTS-only length of the default 4-segment episode.
const publicSpeechSec = 120

// ---- tests ----

// TestPipeline_Run_JingleWrapsEpisode pins §6-4: the episode opens and closes
// with the jingles, episodes.duration_sec — the RSS <itunes:duration> — counts
// them, and they are decoded once per run.
func TestPipeline_Run_JingleWrapsEpisode(t *testing.T) {
	d := defaultDeps()

	require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{}))

	require.Len(t, d.encoder.jingleFormats, 1, "1 run につき 1 回のデコード")
	require.Len(t, d.encoder.calls, 1)
	assertJingleWrapped(t, d.encoder.calls[0].wavPaths)
	ep, _ := d.publicCreated()
	require.NotNil(t, ep)
	assert.Equal(t, publicSpeechSec+jingleSec, ep.DurationSec, "duration_sec に ジングル 22s が乗る")
}

// TestPipeline_Run_JingleDecodeFailureDegrades pins §8: ジングルは番組の装飾
// であり、その欠落は放送を止める理由にならない。The episode ships without
// them and its recorded duration counts only the audio that exists.
func TestPipeline_Run_JingleDecodeFailureDegrades(t *testing.T) {
	d := defaultDeps()
	d.encoder.jingleErr = errors.New("exec: \"ffmpeg\": executable file not found in $PATH")
	p := newPipeline(t, d)
	logs := captureLogs(p)

	require.NoError(t, p.Run(context.Background(), radio.RunOptions{}),
		"ジングル欠落でエピソード生成全体を失敗させない (§8)")

	require.Len(t, d.encoder.calls, 1)
	assertNoJingle(t, d.encoder.calls[0].wavPaths)
	ep, _ := d.publicCreated()
	require.NotNil(t, ep, "エピソードは出荷される")
	assert.Equal(t, publicSpeechSec, ep.DurationSec,
		"欠けたジングルの尺は加算しない — duration_sec は実 mp3 と一致し続ける")
	assert.Contains(t, logs.String(), "jingle decode failed")
	assert.Contains(t, logs.String(), "executable file not found", "原因が Warn ログに残る")
}

// TestPipeline_Run_JinglesAloneAreNotAnEpisode pins the end state B-1 is
// about: a segment-less script must fail the run and write nothing, never
// ship a jingles-only mp3 to rsync / episodes / notify_episode / the public
// feed with exit 0.
//
// It does NOT exercise Jingles.Wrap's empty-input rule — the direct guard
// for that is TestJingles_WrapKeepsEmptyEmpty, which fails without the fix.
// The two conditions are mutually exclusive here by construction, and this
// test documents why: no segments means no engine output, no engine output
// means no WavFormat, and no WavFormat means DecodeJingles refuses. The
// pipeline reaches ConcatToMP3's guard with an empty list either way. That
// is defence in depth, not a reason to let Wrap pad the list — the coupling
// is incidental and one refactor away from evaporating.
func TestPipeline_Run_JinglesAloneAreNotAnEpisode(t *testing.T) {
	d := defaultDeps()
	d.script.noSegments = true

	err := newPipeline(t, d).Run(context.Background(), radio.RunOptions{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no input files")
	assert.Zero(t, d.transfer.calls, "本編ゼロの mp3 は Pi に渡らない")
	assert.Empty(t, d.episodes.created, "episodes に INSERT されない")
	assert.Empty(t, d.jobs.jobs, "notify_episode も regenerate_feed も積まれない")

	require.Len(t, d.encoder.jingleFormats, 1)
	assert.Equal(t, tts.WavFormat{}, d.encoder.jingleFormats[0],
		"エンジン出力がゼロ本なのでフォーマットも導出されない")
}

// TestPipeline_Run_JingleInvalidPairRejected pins the Encoder boundary
// check. An implementation may return a nil error alongside values the
// pipeline cannot use, and each field fails differently: an empty path
// becomes an empty filename in the ffmpeg concat list, a zero duration
// leaves duration_sec under-reporting the mp3 that ships. Both take the §8
// route instead of being trusted.
func TestPipeline_Run_JingleInvalidPairRejected(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*fakeEncoder)
		wantSub string
	}{
		{
			name:    "パスが空",
			mutate:  func(e *fakeEncoder) { e.jingleZero = true },
			wantSub: "no wav path",
		},
		{
			name:    "尺がゼロ",
			mutate:  func(e *fakeEncoder) { e.jingleSilent = true },
			wantSub: "non-positive duration",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := defaultDeps()
			tt.mutate(d.encoder)
			p := newPipeline(t, d)
			logs := captureLogs(p)

			require.NoError(t, p.Run(context.Background(), radio.RunOptions{}))

			require.Len(t, d.encoder.calls, 1)
			for _, call := range d.encoder.calls {
				assertNoJingle(t, call.wavPaths)
				assert.NotContains(t, call.wavPaths, "", "空パスが concat リストに入らない")
			}
			pub, _ := d.episodes.byKind(entity.FeedKindPublic)
			require.NotNil(t, pub)
			assert.Equal(t, publicSpeechSec, pub.DurationSec, "却下したジングルの尺は加算しない")

			// デコード自体は成功しているので "decode failed" とは言わない
			// — 読む人を ffmpeg ではなく Encoder 実装に向ける。
			assert.Contains(t, logs.String(), "unusable pair")
			assert.NotContains(t, logs.String(), "jingle decode failed")
			assert.Contains(t, logs.String(), tt.wantSub, "却下の理由がログに残る")
		})
	}
}

// TestPipeline_Run_JingleUnreadableEngineFormat pins that the parse failure
// is reported where it happens (§8). Downstream the only symptom would be
// DecodeJingles refusing a zero WavFormat — "non-PCM target format tag 0" —
// which says nothing about the actual cause.
//
// It is reported ONCE. An engine emitting unreadable headers emits them for
// every sentence, and a real episode is hundreds of sentences: warning per
// audio buries the very cause the warning exists to surface.
func TestPipeline_Run_JingleUnreadableEngineFormat(t *testing.T) {
	d := defaultDeps()
	d.tts.badWav = true
	p := newPipeline(t, d)
	logs := captureLogs(p)

	require.NoError(t, p.Run(context.Background(), radio.RunOptions{}),
		"ヘッダが読めなくてもセグメント自体は encode できる — 放送は止めない")

	require.Len(t, d.encoder.jingleFormats, 1)
	assert.Equal(t, tts.WavFormat{}, d.encoder.jingleFormats[0])
	require.Len(t, d.encoder.calls, 1)
	assertNoJingle(t, d.encoder.calls[0].wavPaths)

	pub, _ := d.episodes.byKind(entity.FeedKindPublic)
	require.NotNil(t, pub)
	assert.Equal(t, publicSpeechSec, pub.DurationSec)

	// 4 セグメント全部が壊れたヘッダを返しているが、Warn は1本。
	require.Equal(t, 4, d.tts.calls)
	assert.Equal(t, 1, strings.Count(logs.String(), "VOICEVOX wav header unreadable"),
		"真因は残しつつ、1 run 1行に絞る")
	assert.Contains(t, logs.String(), "first_bad_segment=1")
}

// TestPipeline_Run_JingleFormatFollowsEngine pins §12-5: the format asked of
// ffmpeg is the one this run's VOICEVOX output actually has — read from the
// synthesized bytes, never configured. A concat list mixing formats is the
// exact breakage this indirection exists to prevent.
func TestPipeline_Run_JingleFormatFollowsEngine(t *testing.T) {
	d := defaultDeps()

	require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{}))

	require.Len(t, d.encoder.jingleFormats, 1)
	assert.Equal(t,
		tts.WavFormat{AudioFormat: 1, Channels: 1, SampleRate: 24000, BitsPerSample: 16},
		d.encoder.jingleFormats[0],
		"fakeTTS が返す wav (validWav) のフォーマットがそのまま渡る")
}
