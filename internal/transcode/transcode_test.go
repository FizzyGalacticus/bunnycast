package transcode

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArgsVAAPI(t *testing.T) {
	tr := New(WithFFmpeg("definitely-not-ffmpeg"), WithHW(HWVAAPI, "/dev/dri/renderD129"), WithMaxHeight(720), WithVideoBitrate(3000))
	assert.False(t, tr.Available())

	args := strings.Join(tr.Args(Target{URL: "http://up/x.m3u8", Referrer: "http://ref/", UserAgent: "UA"}), " ")
	assert.Contains(t, args, "-init_hw_device vaapi=va:/dev/dri/renderD129")
	assert.Contains(t, args, "-user_agent UA -referer http://ref/")
	assert.Contains(t, args, "-i http://up/x.m3u8")
	assert.Contains(t, args, "-vf bwdif=deint=interlaced,scale=w=-2:h='min(ih,720)',format=nv12,hwupload -c:v h264_vaapi")
	assert.Contains(t, args, "-b:v 3000k -maxrate 4500k -bufsize 6000k")
	assert.True(t, strings.HasSuffix(args, "-flush_packets 1 -f mpegts -mpegts_flags +resend_headers pipe:1"))
	assert.NotContains(t, args, "-map", "the default selection picks the best HLS variant")
}

func TestArgsSoftware(t *testing.T) {
	args := strings.Join(New().Args(Target{URL: "http://up/x"}), " ")
	assert.NotContains(t, args, "vaapi")
	assert.NotContains(t, args, "-referer")
	assert.Contains(t, args, "-c:v libx264 -preset veryfast")
	assert.Contains(t, args, "-user_agent Mozilla/5.0")
}

func TestArgsRelaxedHLS(t *testing.T) {
	tr := New(WithRelaxedHLS(true))
	hls := strings.Join(tr.Args(Target{URL: "https://up/live/index.m3u8?token=x"}), " ")
	assert.Contains(t, hls, "-extension_picky 0 -i https://up/live/index.m3u8?token=x")

	ts := strings.Join(tr.Args(Target{URL: "http://up/live.ts"}), " ")
	assert.NotContains(t, ts, "extension_picky", "the option is fatal for non-HLS inputs")

	off := strings.Join(New().Args(Target{URL: "https://up/index.m3u8"}), " ")
	assert.NotContains(t, off, "extension_picky", "older ffmpeg does not know the option")
}

func TestSupportsRelaxedHLS(t *testing.T) {
	assert.True(t, SupportsRelaxedHLS(t.Context(), fakeFFmpeg(t, "echo '  -extension_picky   <boolean>    .D......... Be picky'\n")))
	assert.False(t, SupportsRelaxedHLS(t.Context(), fakeFFmpeg(t, "echo '  -allowed_extensions <string>'\n")))
	assert.False(t, SupportsRelaxedHLS(t.Context(), "definitely-not-ffmpeg"))
}

func TestCompatible(t *testing.T) {
	assert.True(t, Compatible(""))
	assert.True(t, Compatible("avc1.640028,mp4a.40.2"))
	assert.True(t, Compatible("avc1.64001f"))
	assert.False(t, Compatible("hvc1.1.6.L120.90,mp4a.40.2"))
	assert.False(t, Compatible("avc1.640028,ac-3"))
	assert.False(t, Compatible("mp4v.20.9"))
}

// fakeFFmpeg writes a shell script standing in for ffmpeg.
func fakeFFmpeg(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755))
	return path
}

func TestStream(t *testing.T) {
	tr := New(WithFFmpeg(fakeFFmpeg(t, "printf TS-DATA\n")))
	tr.restartDelay = time.Millisecond
	require.True(t, tr.Available())

	// A live stream that ends has dropped out: it is restarted a few
	// times, then reported.
	var out bytes.Buffer
	require.ErrorIs(t, tr.Stream(context.Background(), &out, "a", Target{URL: "http://up/x"}), errSourceEnded)
	assert.Equal(t, strings.Repeat("TS-DATA", 1+maxRestarts), out.String())
	assert.Eventually(t, func() bool { return tr.Info().Active == 0 }, time.Second, 5*time.Millisecond)
}

// liveFFmpeg is a fake ffmpeg that records each start in a file and then
// streams whole chunks until killed.
func liveFFmpeg(t *testing.T) (path, starts string) {
	t.Helper()
	starts = filepath.Join(t.TempDir(), "starts")
	return fakeFFmpeg(t, "echo started >> "+starts+"\nwhile :; do head -c 12032 /dev/zero; sleep 0.01; done\n"), starts
}

func countStarts(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	return strings.Count(string(b), "started")
}

// syncWriter counts bytes written by a viewer goroutine.
type syncWriter struct {
	mu sync.Mutex
	n  int
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n += len(p)
	return len(p), nil
}

func (w *syncWriter) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

func TestViewersShareOneSession(t *testing.T) {
	ffmpeg, starts := liveFFmpeg(t)
	tr := New(WithFFmpeg(ffmpeg), WithMaxSessions(1), WithIdleGrace(100*time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())

	// A media server's probe, buffer and own ffmpeg all open the channel.
	var wg sync.WaitGroup
	outs := make([]*syncWriter, 3)
	for i := range outs {
		outs[i] = &syncWriter{}
		wg.Go(func() { assert.NoError(t, tr.Stream(ctx, outs[i], "a", Target{Name: "A", URL: "http://up/a"})) })
	}
	require.Eventually(t, func() bool {
		return outs[0].Len() > 0 && outs[1].Len() > 0 && outs[2].Len() > 0
	}, 3*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, countStarts(t, starts), "one ffmpeg for the channel")
	info := tr.Info()
	require.Len(t, info.Sessions, 1)
	assert.Equal(t, SessionInfo{Channel: "a", Name: "A", Viewers: 3}, SessionInfo{Channel: info.Sessions[0].Channel, Name: info.Sessions[0].Name, Viewers: info.Sessions[0].Viewers})

	// The limit counts channels, not viewers.
	require.ErrorIs(t, tr.Stream(context.Background(), &bytes.Buffer{}, "b", Target{}), ErrBusy)

	cancel()
	wg.Wait()

	// A viewer coming back within the grace period rejoins the same
	// process and starts with the backlog.
	late := &syncWriter{}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tr.Stream(ctx2, late, "a", Target{}) }()
	require.Eventually(t, func() bool { return late.Len() >= chunkSize }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, countStarts(t, starts))
	cancel2()
	require.NoError(t, <-done)

	// After the grace period with no viewers, ffmpeg stops and the slot frees.
	require.Eventually(t, func() bool { return tr.Info().Active == 0 }, 3*time.Second, 10*time.Millisecond)
	var out bytes.Buffer
	ctx3, cancel3 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel3()
	require.NoError(t, tr.Stream(ctx3, &out, "b", Target{}))
	assert.Equal(t, 2, countStarts(t, starts))
}

func TestStartTimeout(t *testing.T) {
	tr := New(WithFFmpeg(fakeFFmpeg(t, "exec sleep 10\n")), WithMaxSessions(1), WithStartTimeout(200*time.Millisecond))
	start := time.Now()
	err := tr.Stream(context.Background(), &bytes.Buffer{}, "a", Target{URL: "http://up/x"})
	require.ErrorIs(t, err, ErrNoOutput)
	assert.Less(t, time.Since(start), 3*time.Second)
	assert.Eventually(t, func() bool { return tr.Info().Active == 0 }, time.Second, 5*time.Millisecond, "the slot is freed")
}

func TestFailedSourceReportsError(t *testing.T) {
	var logs bytes.Buffer
	tr := New(
		WithFFmpeg(fakeFFmpeg(t, "echo 'Opening input' >&2; echo 'Server returned 404' >&2; exit 1\n")),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
	)
	err := tr.Stream(context.Background(), &bytes.Buffer{}, "a", Target{URL: "http://up/x"})
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNoOutput)
	assert.ErrorContains(t, err, "Server returned 404", "the error carries ffmpeg's last message")
	assert.Contains(t, logs.String(), `level=ERROR msg="transcode failed"`)
	assert.Contains(t, logs.String(), `ffmpeg="Opening input | Server returned 404"`)
}

func TestUnavailable(t *testing.T) {
	tr := New(WithFFmpeg("definitely-not-ffmpeg"))
	require.ErrorIs(t, tr.Stream(context.Background(), &bytes.Buffer{}, "a", Target{}), ErrUnavailable)
}
