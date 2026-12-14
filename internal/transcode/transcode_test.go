package transcode

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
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
	require.True(t, tr.Available())

	var out bytes.Buffer
	require.NoError(t, tr.Stream(context.Background(), &out, Target{URL: "http://up/x"}))
	assert.Equal(t, "TS-DATA", out.String())
	assert.Equal(t, 0, tr.Info().Active)
}

func TestStreamLimitAndCancel(t *testing.T) {
	tr := New(WithFFmpeg(fakeFFmpeg(t, "exec sleep 10\n")), WithMaxSessions(1))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tr.Stream(ctx, &bytes.Buffer{}, Target{URL: "http://up/x"}) }()

	require.Eventually(t, func() bool { return tr.Info().Active == 1 }, time.Second, 5*time.Millisecond)
	require.ErrorIs(t, tr.Stream(context.Background(), &bytes.Buffer{}, Target{}), ErrBusy)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err, "a viewer leaving is not an error")
	case <-time.After(3 * time.Second):
		t.Fatal("ffmpeg was not stopped")
	}
}

func TestUnavailable(t *testing.T) {
	tr := New(WithFFmpeg("definitely-not-ffmpeg"))
	require.ErrorIs(t, tr.Stream(context.Background(), &bytes.Buffer{}, Target{}), ErrUnavailable)
}
