package radio_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/radio"
	"catchup-feed/internal/repository"
	"catchup-feed/internal/tts"
)

// ---- fakes ----

type fakeArticles struct {
	articles  []repository.RadioArticle
	err       error
	lastSince time.Time
	lastLimit int
}

func (f *fakeArticles) ListSummarizedSince(_ context.Context, since time.Time, limit int) ([]repository.RadioArticle, error) {
	f.lastSince = since
	f.lastLimit = limit
	return f.articles, f.err
}

type fakeEpisodes struct {
	previous    []*entity.Episode
	todayCounts map[string]int // per feed kind (rev numbering)
	countErr    error
	created     []*entity.Episode
	createdSegs [][]*entity.Segment
	createErr   error
	nextID      int64
}

func (f *fakeEpisodes) ListByKind(_ context.Context, feedKind string, _ int) ([]*entity.Episode, error) {
	var out []*entity.Episode
	for _, ep := range f.previous {
		if ep.FeedKind == feedKind {
			out = append(out, ep)
		}
	}
	return out, nil
}

func (f *fakeEpisodes) CountByKindSince(_ context.Context, feedKind string, _ time.Time) (int, error) {
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.todayCounts[feedKind], nil
}

func (f *fakeEpisodes) Create(_ context.Context, episode *entity.Episode, segments []*entity.Segment) error {
	if f.createErr != nil {
		return f.createErr
	}
	if f.nextID == 0 {
		f.nextID = 1
	}
	episode.ID = f.nextID
	f.nextID++
	f.created = append(f.created, episode)
	f.createdSegs = append(f.createdSegs, segments)
	return nil
}

// byKind returns the last created episode of the kind plus its segments.
func (f *fakeEpisodes) byKind(kind string) (*entity.Episode, []*entity.Segment) {
	for i := len(f.created) - 1; i >= 0; i-- {
		if f.created[i].FeedKind == kind {
			return f.created[i], f.createdSegs[i]
		}
	}
	return nil, nil
}

type enqueued struct {
	kind    string
	payload json.RawMessage
}

type fakeJobs struct {
	jobs []enqueued
	// failKind makes Enqueue fail for that job kind only; "" = never.
	failKind string
}

func (f *fakeJobs) Enqueue(_ context.Context, kind string, payload json.RawMessage, _ time.Time) (int64, error) {
	if f.failKind != "" && kind == f.failKind {
		return 0, errors.New("pg down")
	}
	f.jobs = append(f.jobs, enqueued{kind: kind, payload: payload})
	return int64(len(f.jobs)), nil
}

type fakeScript struct {
	err      error
	articles []repository.RadioArticle // captured input (C-12 flow check)
	// noSegments returns a segment-less episode without an error — the shape
	// that must never reach the Pi as a jingles-only mp3.
	noSegments bool
}

func (f *fakeScript) GenerateEpisode(_ context.Context, _ time.Time, articles []repository.RadioArticle) ([]*entity.Segment, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.articles = articles
	if f.noSegments {
		return nil, nil
	}
	segments := []*entity.Segment{{Position: 1, Kind: entity.SegmentKindIntro, Script: "イントロ。"}}
	for i, a := range articles {
		id := a.ID
		segments = append(segments, &entity.Segment{
			Position: i + 2, Kind: entity.SegmentKindNews, ArticleID: &id,
			Script: fmt.Sprintf("ニュース%d。", i+1),
		})
	}
	segments = append(segments, &entity.Segment{
		Position: len(articles) + 2, Kind: entity.SegmentKindOutro, Script: "アウトロ。",
	})
	return segments, nil
}

// validWav is a syntactically valid PCM wav for the fake synthesizer — the
// jingle format is derived from real output bytes (§12-5).
func validWav() []byte {
	const (
		sampleRate = 24000
		dataSize   = sampleRate / 20 * 2 // 50ms, mono 16-bit
	)
	b := []byte("RIFF")
	b = binary.LittleEndian.AppendUint32(b, 36+dataSize)
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	b = binary.LittleEndian.AppendUint16(b, 1) // PCM
	b = binary.LittleEndian.AppendUint16(b, 1) // mono
	b = binary.LittleEndian.AppendUint32(b, sampleRate)
	b = binary.LittleEndian.AppendUint32(b, sampleRate*2) // byte rate
	b = binary.LittleEndian.AppendUint16(b, 2)            // block align
	b = binary.LittleEndian.AppendUint16(b, 16)           // bits per sample
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, dataSize)
	return append(b, make([]byte, dataSize)...)
}

type fakeTTS struct {
	err error
	// badWav returns payloads whose RIFF header cannot be parsed. The bytes
	// still reach ffmpeg (they encode or they do not — not this pipeline's
	// call); only the jingle format derivation loses out.
	badWav         bool
	calls          int
	scripts        []string
	speakerName    string // "" = "ずんだもん"
	speakerNameErr error
}

func (f *fakeTTS) SynthesizeScript(_ context.Context, script string) ([]tts.Audio, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	f.scripts = append(f.scripts, script)
	data := validWav()
	if f.badWav {
		data = []byte("not-a-riff-wave-payload")
	}
	return []tts.Audio{{Data: data, Duration: 30 * time.Second}}, nil
}

func (f *fakeTTS) SpeakerName(_ context.Context) (string, error) {
	if f.speakerNameErr != nil {
		return "", f.speakerNameErr
	}
	if f.speakerName == "" {
		return "ずんだもん", nil
	}
	return f.speakerName, nil
}

type encodeCall struct {
	outPath  string
	wavPaths []string
	tags     tts.ID3
}

// jingle durations the fake encoder reports, mirroring the real embedded
// assets (opening 10.0s / ending 12.0s). jingleSec is what every episode's
// DurationSec gains as a result (§6-4) — derived, not restated, so swapping
// an asset cannot leave a third value silently out of step.
const (
	fakeOpeningJingle = 10 * time.Second
	fakeEndingJingle  = 12 * time.Second
	jingleSec         = int((fakeOpeningJingle + fakeEndingJingle) / time.Second)
)

type fakeEncoder struct {
	err   error
	calls []encodeCall
	// jingleErr fails DecodeJingles (ffmpeg 不在・mp3 破損・フォーマット
	// 不一致の代表) — the episode must still ship (§8).
	jingleErr error
	// jingleZero returns a zero-value pair with a NIL error — a contract
	// violation tts.FFmpeg never commits, but Encoder is an interface and the
	// pipeline must not put an empty filename into a concat list on anyone's
	// say-so.
	jingleZero bool
	// jingleSilent returns real paths with zero durations and a nil error:
	// the same contract violation one field over, where the concat list would
	// be fine but duration_sec would silently under-report the mp3.
	jingleSilent bool
	// jingleFormats records the wav format each decode was asked for: it must
	// be the format this run's engine actually produced (§12-5).
	jingleFormats []tts.WavFormat
}

func (f *fakeEncoder) ConcatToMP3(_ context.Context, wavPaths []string, outPath string, tags tts.ID3) error {
	if f.err != nil {
		return f.err
	}
	// Mirrors the real encoder's first guard (tts.FFmpeg.ConcatToMP3): an
	// empty list is refused, so no test can quietly assert an episode built
	// from no programme audio.
	if len(wavPaths) == 0 {
		return errors.New("ffmpeg: no input files")
	}
	f.calls = append(f.calls, encodeCall{outPath: outPath, wavPaths: wavPaths, tags: tags})
	return os.WriteFile(outPath, []byte("mp3-bytes"), 0o600)
}

func (f *fakeEncoder) DecodeJingles(_ context.Context, dir string, format tts.WavFormat) (tts.Jingles, error) {
	f.jingleFormats = append(f.jingleFormats, format)
	if f.jingleErr != nil {
		return tts.Jingles{}, f.jingleErr
	}
	// Mirrors tts.FFmpeg's own refusal (pcmCodec): a format it cannot target
	// is an error, never a decode. Without this the fake would happily
	// "decode" jingles from a zero WavFormat the real encoder rejects.
	if format.AudioFormat != 1 {
		return tts.Jingles{}, fmt.Errorf("fake: non-PCM target format tag %d", format.AudioFormat)
	}
	if f.jingleZero {
		return tts.Jingles{}, nil
	}
	opening := tts.Jingle{Path: filepath.Join(dir, "jingle_opening.wav"), Duration: fakeOpeningJingle}
	ending := tts.Jingle{Path: filepath.Join(dir, "jingle_ending.wav"), Duration: fakeEndingJingle}
	if f.jingleSilent {
		opening.Duration, ending.Duration = 0, 0
	}
	return tts.Jingles{Opening: opening, Ending: ending}, nil
}

type fakeTransfer struct {
	err        error
	calls      int
	filenames  []string
	localPaths []string
}

func (f *fakeTransfer) Transfer(_ context.Context, localPath, filename string) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	f.filenames = append(f.filenames, filename)
	f.localPaths = append(f.localPaths, localPath)
	return "/data/episodes/" + filename, nil
}

// ---- harness ----

type deps struct {
	articles *fakeArticles
	episodes *fakeEpisodes
	jobs     *fakeJobs
	script   *fakeScript
	tts      *fakeTTS
	encoder  *fakeEncoder
	transfer *fakeTransfer
	out      *bytes.Buffer
}

func (d *deps) publicCreated() (*entity.Episode, []*entity.Segment) {
	return d.episodes.byKind(entity.FeedKindPublic)
}

func fixedNow() time.Time {
	return time.Date(2026, 7, 5, 4, 30, 0, 0, time.UTC)
}

func newPipeline(t *testing.T, d *deps) *radio.Pipeline {
	t.Helper()
	cfg := radio.Config{
		ShowName:    "pulse",
		MaxArticles: 8,
		Location:    time.UTC,
		EpisodesDir: "/data/episodes",
	}
	return &radio.Pipeline{
		Articles: d.articles,
		Episodes: d.episodes,
		Jobs:     d.jobs,
		Script:   d.script,
		TTS:      d.tts,
		Encoder:  d.encoder,
		Transfer: d.transfer,
		Config:   cfg,
		Now:      fixedNow,
		Out:      d.out,
	}
}

func defaultDeps() *deps {
	return &deps{
		articles: &fakeArticles{articles: []repository.RadioArticle{
			{ID: 10, Title: "記事A", URL: "https://example.com/a", Category: "golang",
				SourceName: "Go Blog", Summary: "要約A", PublishedAt: fixedNow().Add(-10 * time.Hour)},
			{ID: 20, Title: "記事B", URL: "https://example.com/b", Category: "ai",
				SourceName: "AI News", Summary: "要約B", PublishedAt: fixedNow().Add(-5 * time.Hour)},
		}},
		episodes: &fakeEpisodes{nextID: 55, todayCounts: map[string]int{}},
		jobs:     &fakeJobs{},
		script:   &fakeScript{},
		tts:      &fakeTTS{},
		encoder:  &fakeEncoder{},
		transfer: &fakeTransfer{},
		out:      &bytes.Buffer{},
	}
}

// ---- tests ----

func TestPipeline_Run_Success(t *testing.T) {
	d := defaultDeps()
	p := newPipeline(t, d)

	require.NoError(t, p.Run(context.Background(), radio.RunOptions{}))

	// episode registration (§6-5)
	ep, segs := d.publicCreated()
	require.NotNil(t, ep)
	assert.Equal(t, entity.FeedKindPublic, ep.FeedKind)
	assert.Equal(t, "pulse 2026-07-05", ep.Title)
	assert.True(t, ep.PublishedAt.Equal(fixedNow()),
		"published_at must be the selection timestamp, not left to the DB INSERT time")
	assert.Equal(t, "/data/episodes/2026-07-05.mp3", ep.AudioPath)
	assert.Equal(t, int64(len("mp3-bytes")), ep.AudioBytes)
	assert.Equal(t, 120+jingleSec, ep.DurationSec, "4 segments x 30s + ジングル 22s (§6-4)")
	assert.Contains(t, ep.ShowNotes, "https://example.com/a")
	assert.Contains(t, ep.ShowNotes, "https://example.com/b")
	assert.True(t, strings.HasSuffix(ep.ShowNotes, "音声合成: VOICEVOX:ずんだもん"),
		"U-13: show notes must end with the VOICEVOX speaker credit, got:\n%s", ep.ShowNotes)
	require.Len(t, segs, 4)

	// jobs for the Pi worker (§6-5, C-4)
	require.Len(t, d.jobs.jobs, 2)
	assert.Equal(t, entity.JobKindRegenerateFeed, d.jobs.jobs[0].kind)
	assert.Equal(t, entity.JobKindNotifyEpisode, d.jobs.jobs[1].kind)
	assert.JSONEq(t, `{"episode_id":55}`, string(d.jobs.jobs[1].payload))

	// encoding got every wav and the ID3 tags (§6-4)
	require.Len(t, d.encoder.calls, 1, "1 run = 1 エピソード (D-50)")
	require.Len(t, d.episodes.created, 1)
	assert.Len(t, d.encoder.calls[0].wavPaths, 4+2, "4 セグメント + オープニング/エンディング")
	assert.Equal(t, "pulse 2026-07-05", d.encoder.calls[0].tags.Title)
	assert.Equal(t, "2026-07-05", d.encoder.calls[0].tags.Date)
}

// TestPipeline_Run_WindowClosure pins the SELECT-to-INSERT window fix as a
// two-run scenario: run 1 selects at T0 and records T0 as published_at, so
// run 2's cursor is exactly T0. A summary the worker inserted while run 1
// was still generating (created_at = T0+ε) satisfies the repository query
// `created_at > T0` and is selected by run 2 — nothing is lost, no matter
// how long run 1's LLM/TTS stages took (Ollama 縮退モードで顕著な窓).
func TestPipeline_Run_WindowClosure(t *testing.T) {
	t0 := fixedNow()

	// Run 1: batch selects at t0, INSERT happens arbitrarily later.
	run1 := defaultDeps()
	require.NoError(t, newPipeline(t, run1).Run(context.Background(), radio.RunOptions{}))
	ep1, _ := run1.publicCreated()
	require.NotNil(t, ep1)
	require.True(t, ep1.PublishedAt.Equal(t0),
		"run 1 must record its selection timestamp as published_at")

	// Run 2: the previous public episode is run 1's row.
	run2 := defaultDeps()
	run2.episodes.previous = []*entity.Episode{ep1}
	p2 := newPipeline(t, run2)
	p2.Now = func() time.Time { return t0.Add(24 * time.Hour) }

	require.NoError(t, p2.Run(context.Background(), radio.RunOptions{}))

	assert.True(t, run2.articles.lastSince.Equal(t0),
		"run 2's cursor must equal run 1's selection time, not its INSERT time")
}

func TestPipeline_Run_SelectionCursor(t *testing.T) {
	t.Run("first run uses the zero time", func(t *testing.T) {
		d := defaultDeps()
		require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{}))
		assert.True(t, d.articles.lastSince.IsZero())
	})

	t.Run("subsequent runs start from the last public episode", func(t *testing.T) {
		d := defaultDeps()
		prev := fixedNow().Add(-24 * time.Hour)
		d.episodes.previous = []*entity.Episode{
			{ID: 1, FeedKind: entity.FeedKindPublic, PublishedAt: prev},
		}
		require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{}))
		assert.Equal(t, prev, d.articles.lastSince, "§6-1: 前回 public エピソード以降")
	})

	t.Run("private episodes never move the cursor", func(t *testing.T) {
		d := defaultDeps()
		d.episodes.previous = []*entity.Episode{
			{ID: 2, FeedKind: entity.FeedKindPrivate, PublishedAt: fixedNow().Add(-time.Hour)},
		}
		require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{}))
		assert.True(t, d.articles.lastSince.IsZero())
	})

	t.Run("explicit override wins", func(t *testing.T) {
		d := defaultDeps()
		since := fixedNow().Add(-48 * time.Hour)
		require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{Since: &since}))
		assert.Equal(t, since, d.articles.lastSince)
	})
}

func TestPipeline_Run_NoArticlesSkips(t *testing.T) {
	d := defaultDeps()
	d.articles.articles = nil
	p := newPipeline(t, d)

	err := p.Run(context.Background(), radio.RunOptions{})

	require.ErrorIs(t, err, radio.ErrNoArticles, "D-1: 記事ゼロはスキップ")
	assert.Empty(t, d.episodes.created)
	assert.Empty(t, d.jobs.jobs)
	assert.Equal(t, 0, d.tts.calls)
}

func TestPipeline_Run_RevOnSameDayRerun(t *testing.T) {
	tests := []struct {
		name       string
		todayCount int
		wantTitle  string
		wantAudio  string
	}{
		{name: "first run of the day", todayCount: 0,
			wantTitle: "pulse 2026-07-05", wantAudio: "/data/episodes/2026-07-05.mp3"},
		{name: "second run appends rev2", todayCount: 1,
			wantTitle: "pulse 2026-07-05 rev2", wantAudio: "/data/episodes/2026-07-05-rev2.mp3"},
		{name: "third run appends rev3", todayCount: 2,
			wantTitle: "pulse 2026-07-05 rev3", wantAudio: "/data/episodes/2026-07-05-rev3.mp3"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := defaultDeps()
			d.episodes.todayCounts[entity.FeedKindPublic] = tt.todayCount
			// 過去の私的エピソードの行 (D-50 で廃止) は rev を進めない。
			d.episodes.todayCounts[entity.FeedKindPrivate] = 5
			require.NoError(t, newPipeline(t, d).Run(context.Background(), radio.RunOptions{}))

			ep, _ := d.publicCreated()
			require.NotNil(t, ep)
			assert.Equal(t, tt.wantTitle, ep.Title, "§6-6: rev 付き新規版")
			assert.Equal(t, tt.wantAudio, ep.AudioPath,
				"same-day re-run must not overwrite the previous mp3")
		})
	}
}

// TestPipeline_Run_FailuresWriteNothing pins §6-6: any mid-pipeline failure
// leaves the DB untouched (no episode row, no jobs).
func TestPipeline_Run_FailuresWriteNothing(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*deps)
		wantSub string
	}{
		{
			name:    "article selection fails",
			mutate:  func(d *deps) { d.articles.err = errors.New("pg down") },
			wantSub: "select articles",
		},
		{
			name:    "script generation fails (all LLM providers down)",
			mutate:  func(d *deps) { d.script.err = errors.New("all generate providers failed") },
			wantSub: "generate script",
		},
		{
			name:    "VOICEVOX unreachable skips the day (§8)",
			mutate:  func(d *deps) { d.tts.err = errors.New("connection refused") },
			wantSub: "tts segment",
		},
		{
			// U-13: クレジット表記なしでの配信は不可 — the run aborts
			// instead of shipping a credit-less episode.
			name:    "VOICEVOX speaker name unresolved skips the day (U-13)",
			mutate:  func(d *deps) { d.tts.speakerNameErr = errors.New("connection refused") },
			wantSub: "speaker name",
		},
		{
			name:    "ffmpeg failure",
			mutate:  func(d *deps) { d.encoder.err = errors.New("exit status 1") },
			wantSub: "encode",
		},
		{
			name:    "rsync failure",
			mutate:  func(d *deps) { d.transfer.err = errors.New("rsync: connection unexpectedly closed") },
			wantSub: "rsync",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := defaultDeps()
			tt.mutate(d)
			err := newPipeline(t, d).Run(context.Background(), radio.RunOptions{})

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantSub)
			assert.Empty(t, d.episodes.created, "failed run must not insert an episode (§6-6)")
			assert.Empty(t, d.jobs.jobs, "failed run must not enqueue jobs")
		})
	}
}

func TestPipeline_Run_EpisodeInsertFailureEnqueuesNothing(t *testing.T) {
	d := defaultDeps()
	d.episodes.createErr = errors.New("unique violation")

	err := newPipeline(t, d).Run(context.Background(), radio.RunOptions{})

	require.Error(t, err)
	assert.Empty(t, d.jobs.jobs, "jobs are enqueued only after the episode row exists")
}

// TestPipeline_Run_JobEnqueueFailure pins that a failed enqueue surfaces as a
// run error (exit 1 → 管理者への通知) even though the episode row is already
// committed — a silently missing notify_episode would look like a normal day.
func TestPipeline_Run_JobEnqueueFailure(t *testing.T) {
	tests := []struct {
		failKind  string
		wantKinds []string // jobs registered before the failure
	}{
		{failKind: entity.JobKindRegenerateFeed},
		{failKind: entity.JobKindNotifyEpisode, wantKinds: []string{entity.JobKindRegenerateFeed}},
	}
	for _, tt := range tests {
		t.Run(tt.failKind, func(t *testing.T) {
			d := defaultDeps()
			d.jobs.failKind = tt.failKind

			err := newPipeline(t, d).Run(context.Background(), radio.RunOptions{})

			require.Error(t, err)
			assert.Contains(t, err.Error(), "enqueue "+tt.failKind)
			assert.Len(t, d.episodes.created, 1, "ジョブ登録はエピソード確定後")
			var kinds []string
			for _, job := range d.jobs.jobs {
				kinds = append(kinds, job.kind)
			}
			assert.Equal(t, tt.wantKinds, kinds)
		})
	}
}

func TestPipeline_Run_DryRun(t *testing.T) {
	d := defaultDeps()
	p := newPipeline(t, d)

	require.NoError(t, p.Run(context.Background(), radio.RunOptions{DryRun: true}))

	assert.Equal(t, 0, d.tts.calls, "dry-run stops before TTS")
	assert.Empty(t, d.episodes.created, "dry-run writes nothing to the DB")
	assert.Empty(t, d.jobs.jobs)

	printed := d.out.String()
	assert.Contains(t, printed, "pulse 2026-07-05")
	assert.Contains(t, printed, "イントロ。", "scripts go to stdout for prompt/speaker tuning (D-2)")
	assert.Contains(t, printed, "https://example.com/a", "show notes preview")
	assert.Contains(t, printed, "音声合成: VOICEVOX:ずんだもん", "show notes preview carries the credit (U-13)")
}

// TestPipeline_Run_DryRunWithoutEngine pins that dry-run stays usable when
// the VOICEVOX engine is unreachable (D-2: プロンプト調整はエンジン不要):
// the unresolved speaker name becomes a placeholder instead of an error.
func TestPipeline_Run_DryRunWithoutEngine(t *testing.T) {
	d := defaultDeps()
	d.tts.speakerNameErr = errors.New("connection refused")
	p := newPipeline(t, d)

	require.NoError(t, p.Run(context.Background(), radio.RunOptions{DryRun: true}))

	assert.Empty(t, d.episodes.created)
	assert.Contains(t, d.out.String(), "音声合成: VOICEVOX:(話者名未解決)")
}

func TestPipeline_Run_OverflowGoesToShowNotesOnly(t *testing.T) {
	d := defaultDeps()
	// 3 articles, cap 2: the oldest drops to the show notes.
	d.articles.articles = append(d.articles.articles, repository.RadioArticle{
		ID: 30, Title: "記事C", URL: "https://example.com/c", Category: "infra",
		SourceName: "Infra Weekly", Summary: "要約C", PublishedAt: fixedNow().Add(-2 * time.Hour),
	})
	p := newPipeline(t, d)
	p.Config.MaxArticles = 2

	require.NoError(t, p.Run(context.Background(), radio.RunOptions{}))

	require.Len(t, d.script.articles, 2, "only featured articles reach the script LLM")
	ep, _ := d.publicCreated()
	assert.Contains(t, ep.ShowNotes, "https://example.com/a",
		"overflow article still appears in the show notes (§6-1)")
	assert.Contains(t, ep.ShowNotes, "紹介しきれなかった記事")
}
