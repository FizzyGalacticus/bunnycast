package aggregator

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/guide"
	"github.com/FizzyGalacticus/bunnycast/internal/probe"
	"github.com/FizzyGalacticus/bunnycast/internal/sources"
)

type fakeFetcher struct {
	mu      sync.Mutex
	fetched []string
}

func (f *fakeFetcher) Reference(context.Context) (*sources.Reference, error) {
	return nil, errors.New("offline")
}

func (f *fakeFetcher) Fetch(_ context.Context, src catalog.Source, _ *sources.Reference) ([]catalog.Channel, error) {
	f.mu.Lock()
	f.fetched = append(f.fetched, src.ID)
	f.mu.Unlock()
	switch src.ID {
	case "good":
		return []catalog.Channel{
			{ID: "g1", Name: "News One", URL: "http://up/1.m3u8", Country: "US", LanguageNames: []string{"English"},
				Categories: []string{"news"}, Referrer: "http://ref/", GuideRefs: []catalog.GuideRef{{URL: "http://g", ChannelID: "n1"}}},
			{ID: "g2", Name: `Movies "24"`, URL: "http://up/2.m3u8", Group: "Movies"},
		}, nil
	case "empty":
		return nil, nil
	}
	return nil, errors.New("boom")
}

type fakeBuilder struct {
	mu      sync.Mutex
	targets []guide.Target
	extra   []string
	builds  int
}

func (b *fakeBuilder) Build(_ context.Context, targets []guide.Target, extra []string, _ string) (guide.Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.targets, b.extra = targets, extra
	b.builds++
	matches := map[string]guide.Match{}
	if len(targets) > 0 {
		matches[targets[0].OutID] = guide.Match{URL: "http://g", ChannelID: "n1", Programmes: 3}
	}
	return guide.Result{Channels: len(targets), Matched: len(matches), Matches: matches}, nil
}

func (b *fakeBuilder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.builds
}

type fakeProber struct{}

func (fakeProber) Run(_ context.Context, targets []probe.Target, _ int, onResult func(probe.Target, catalog.ProbeResult)) {
	for _, t := range targets {
		onResult(t, catalog.ProbeResult{Status: catalog.StatusOnline, Height: 720, CheckedAt: time.Now()})
	}
}

func setup(t *testing.T, opts ...Option) (*Service, *catalog.Store, *fakeFetcher, *fakeBuilder) {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	store, err := catalog.Open(ctx, filepath.Join(dir, "db.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.SyncBuiltins(ctx, []catalog.Source{
		{ID: "good", Name: "Good", Kind: catalog.KindM3U, URL: "http://x", Enabled: true, GuideURL: "http://source-guide"},
		{ID: "bad", Name: "Bad", Kind: catalog.KindM3U, URL: "http://y", Enabled: true},
		{ID: "empty", Name: "Empty", Kind: catalog.KindM3U, URL: "http://z", Enabled: true},
		{ID: "off", Name: "Off", Kind: catalog.KindM3U, URL: "http://w", Enabled: false},
	}))
	f, b := &fakeFetcher{}, &fakeBuilder{}
	return New(store, f, b, fakeProber{}, dir, opts...), store, f, b
}

func TestRefreshAndPlaylist(t *testing.T) {
	svc, store, f, b := setup(t, WithTranscoding(true))
	ctx := context.Background()

	svc.refresh(ctx, nil)
	assert.ElementsMatch(t, []string{"good", "bad", "empty"}, f.fetched, "disabled sources are skipped")
	st := svc.Status().Refresh
	assert.False(t, st.Running)
	assert.Equal(t, 3, st.Done)
	assert.Equal(t, []string{"bad: boom", "empty: source returned no channels"}, st.Errors)

	srcs, err := store.Sources(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, srcs[0].Channels)
	assert.Equal(t, "boom", srcs[1].LastError)

	_, err = store.AddToLineup(ctx, []string{"g1", "g2"})
	require.NoError(t, err)

	svc.buildGuide(ctx)
	require.Len(t, b.targets, 2)
	assert.Equal(t, "g1", b.targets[0].OutID)
	assert.Equal(t, 1, b.targets[0].Number)
	assert.Equal(t, []string{"http://source-guide"}, b.extra)

	items, err := svc.Lineup(ctx)
	require.NoError(t, err)
	require.NotNil(t, items[0].Guide)
	assert.Equal(t, 3, items[0].Guide.Programmes)
	assert.Nil(t, items[1].Guide)

	// The guide result survives a restart.
	again := New(store, f, b, fakeProber{}, svc.dataDir)
	require.NotNil(t, again.Status().Guide.Last)

	var buf bytes.Buffer
	require.NoError(t, svc.WritePlaylist(ctx, &buf, "http://host:8080", ""))
	out := buf.String()
	assert.True(t, strings.HasPrefix(out, `#EXTM3U x-tvg-url="http://host:8080/guide.xml" url-tvg="http://host:8080/guide.xml"`))
	assert.Contains(t, out, `#EXTINF:-1 channel-id="g1" tvg-id="g1" tvg-name="News One" tvg-chno="1" channel-number="1" group-title="news" tvg-country="US" tvg-language="English",News One`)
	assert.Contains(t, out, "#EXTVLCOPT:http-referrer=http://ref/\nhttp://up/1.m3u8\n")
	assert.Contains(t, out, `tvg-name="Movies '24'"`)

	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 100, StreamMode: StreamRedirect, ExtraGuides: []string{" http://extra/guide.xml ", ""}})
	require.NoError(t, err)
	buf.Reset()
	require.NoError(t, svc.WritePlaylist(ctx, &buf, "http://host:8080", ""))
	assert.Contains(t, buf.String(), "http://host:8080/stream/g1\n")
	assert.Contains(t, buf.String(), `tvg-chno="101"`)

	c, err := svc.StreamChannel(ctx, "g2")
	require.NoError(t, err)
	assert.Equal(t, "http://up/2.m3u8", c.URL)
	_, err = svc.StreamChannel(ctx, "zzz")
	require.ErrorIs(t, err, catalog.ErrNotFound)

	// Auto transcodes only channels with probed, incompatible codecs.
	require.NoError(t, store.SetProbe(ctx, "g2", catalog.ProbeResult{Status: catalog.StatusOnline, Codecs: "hvc1.1,mp4a.40.2", CheckedAt: time.Now()}))
	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: StreamAuto})
	require.NoError(t, err)
	buf.Reset()
	require.NoError(t, svc.WritePlaylist(ctx, &buf, "http://host:8080", ""))
	assert.Contains(t, buf.String(), "#EXTVLCOPT:http-referrer=http://ref/\nhttp://up/1.m3u8\n")
	assert.Contains(t, buf.String(), "\nhttp://host:8080/transcode/g2\n")

	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: StreamTranscode})
	require.NoError(t, err)
	buf.Reset()
	require.NoError(t, svc.WritePlaylist(ctx, &buf, "http://host:8080", ""))
	assert.Contains(t, buf.String(), "\nhttp://host:8080/transcode/g1\n")
	assert.NotContains(t, buf.String(), "EXTVLCOPT", "the server sends upstream headers itself")
}

func TestSettingsValidation(t *testing.T) {
	svc, _, _, _ := setup(t)
	ctx := context.Background()

	st, err := svc.Settings(ctx)
	require.NoError(t, err)
	assert.Equal(t, defaultSettings(), st)

	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 0, StreamMode: StreamDirect})
	require.Error(t, err)
	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: "proxy"})
	require.Error(t, err)
	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: StreamAuto})
	require.NoError(t, err)
	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: "bogus"})
	require.Error(t, err)
	_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: StreamDirect, ExtraGuides: []string{"ftp://x"}})
	require.Error(t, err)

	saved, err := svc.SaveSettings(ctx, Settings{StartNumber: 5, StreamMode: StreamDirect, ExtraGuides: []string{" https://g/x.xml "}})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://g/x.xml"}, saved.ExtraGuides)
	st, err = svc.Settings(ctx)
	require.NoError(t, err)
	assert.Equal(t, saved, st)
}

func TestCheck(t *testing.T) {
	svc, store, _, _ := setup(t)
	ctx := context.Background()
	svc.refresh(ctx, []string{"good"})
	_, err := store.AddToLineup(ctx, []string{"g1"})
	require.NoError(t, err)

	n, err := svc.StartCheck(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "no IDs checks the lineup")
	require.Eventually(t, func() bool { return !svc.Status().Check.Running }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, svc.Status().Check.Online)

	chans, err := store.Channels(ctx, []string{"g1"})
	require.NoError(t, err)
	assert.Equal(t, catalog.StatusOnline, chans["g1"].Status)
	assert.Equal(t, "720p", chans["g1"].Quality)
}

func TestAddSource(t *testing.T) {
	svc, store, _, _ := setup(t)
	ctx := context.Background()

	_, err := svc.AddSource(ctx, NewSource{URL: "not a url"})
	require.Error(t, err)
	_, err = svc.AddSource(ctx, NewSource{URL: "http://ok/list.m3u", GuideURL: "file:///etc/passwd"})
	require.Error(t, err)

	src, err := svc.AddSource(ctx, NewSource{Name: " Mine ", URL: "http://ok/list.m3u", Country: "us", Language: "ENG"})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(src.ID, "custom-"))
	assert.Equal(t, "US", src.Country)
	assert.Equal(t, "eng", src.Language)

	got, err := store.Source(ctx, src.ID)
	require.NoError(t, err)
	assert.Equal(t, "Mine", got.Name)
	assert.Equal(t, []string{src.ID}, <-svc.refreshReq, "the new source is queued for refresh")
}

func TestRunRefreshesStaleSourcesThenStops(t *testing.T) {
	svc, _, f, b := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()

	require.Eventually(t, func() bool { return b.count() == 1 }, 2*time.Second, 5*time.Millisecond)
	f.mu.Lock()
	assert.Len(t, f.fetched, 3)
	f.mu.Unlock()

	require.NoError(t, svc.RequestRefresh([]string{"good"}))
	require.Eventually(t, func() bool { return b.count() == 2 }, 2*time.Second, 5*time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestPlaylistTranscodeChoices(t *testing.T) {
	ctx := context.Background()
	playlist := func(t *testing.T, svc *Service, mode string) string {
		t.Helper()
		var buf bytes.Buffer
		require.NoError(t, svc.WritePlaylist(ctx, &buf, "http://host", mode))
		return buf.String()
	}

	t.Run("per channel and per request", func(t *testing.T) {
		svc, store, _, _ := setup(t, WithTranscoding(true))
		svc.refresh(ctx, nil)
		_, err := store.AddToLineup(ctx, []string{"g1", "g2"})
		require.NoError(t, err)

		// Direct by default: transcoding is opt-in.
		out := playlist(t, svc, "")
		assert.NotContains(t, out, "/transcode/")

		// One channel opts in while the rest stay direct.
		require.NoError(t, store.UpdateLineupEntry(ctx, "g2", catalog.Override{Transcode: catalog.TranscodeAlways}))
		out = playlist(t, svc, "")
		assert.Contains(t, out, "http://up/1.m3u8\n")
		assert.Contains(t, out, "\nhttp://host/transcode/g2\n")

		// A channel that opts out stays untouched by ?mode=transcode, and
		// falls back to the direct URL rather than a redirect.
		require.NoError(t, store.UpdateLineupEntry(ctx, "g2", catalog.Override{Transcode: catalog.TranscodeNever}))
		out = playlist(t, svc, StreamTranscode)
		assert.Contains(t, out, "\nhttp://host/transcode/g1\n")
		assert.Contains(t, out, "\nhttp://up/2.m3u8\n")

		// ?mode= wins over the saved setting for that playlist only.
		_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: StreamTranscode})
		require.NoError(t, err)
		out = playlist(t, svc, StreamDirect)
		assert.NotContains(t, out, "/transcode/")
		assert.Contains(t, playlist(t, svc, ""), "/transcode/g1")

		var buf bytes.Buffer
		require.ErrorIs(t, svc.WritePlaylist(ctx, &buf, "http://host", "proxy"), ErrStreamMode)
	})

	t.Run("without a transcoder", func(t *testing.T) {
		svc, store, _, _ := setup(t)
		svc.refresh(ctx, nil)
		_, err := store.AddToLineup(ctx, []string{"g1", "g2"})
		require.NoError(t, err)
		require.NoError(t, store.UpdateLineupEntry(ctx, "g2", catalog.Override{Transcode: catalog.TranscodeAlways}))
		// Saved settings may predate swapping to an image without ffmpeg.
		_, err = svc.SaveSettings(ctx, Settings{StartNumber: 1, StreamMode: StreamTranscode})
		require.NoError(t, err)

		assert.NotContains(t, playlist(t, svc, ""), "/transcode/", "falls back to working URLs")
		var buf bytes.Buffer
		require.ErrorIs(t, svc.WritePlaylist(ctx, &buf, "http://host", StreamAuto), ErrNoTranscoder)
	})
}
