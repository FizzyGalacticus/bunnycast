package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
)

// liveTranscoder runs a real Transcoder whose ffmpeg is a script that
// records its PID and streams until killed.
func liveTranscoder(t *testing.T) (*transcode.Transcoder, string) {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := "#!/bin/sh\necho $$ > " + pidFile + "\nwhile :; do head -c 12032 /dev/zero; sleep 0.01; done\n"
	ffmpeg := filepath.Join(dir, "ffmpeg")
	require.NoError(t, os.WriteFile(ffmpeg, []byte(script), 0o755))
	return transcode.New(transcode.WithFFmpeg(ffmpeg), transcode.WithIdleGrace(200*time.Millisecond)), pidFile
}

func processGone(t *testing.T, pidFile string) bool {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	return syscall.Kill(pid, 0) == syscall.ESRCH
}

// TestTranscodeStopsWhenLastClientLeaves checks the whole chain: a client
// hanging up cancels its request, and the last one leaving stops ffmpeg.
func TestTranscodeStopsWhenLastClientLeaves(t *testing.T) {
	_, app, store := setup(t)
	tc, pidFile := liveTranscoder(t)
	srv := httptest.NewServer(NewServer(store, app, WithTranscoder(tc)))
	defer srv.Close()

	get := func() *http.Response {
		resp, err := http.Get(srv.URL + "/transcode/a1")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		_, err = io.ReadFull(resp.Body, make([]byte, 64*1024))
		require.NoError(t, err)
		return resp
	}
	first, second := get(), get()
	require.Equal(t, 1, tc.Info().Active)
	require.Equal(t, 2, tc.Info().Sessions[0].Viewers)

	_ = first.Body.Close()
	require.Eventually(t, func() bool { return tc.Info().Sessions[0].Viewers == 1 }, 3*time.Second, 10*time.Millisecond)
	assert.False(t, processGone(t, pidFile), "ffmpeg keeps running for the remaining viewer")

	_ = second.Body.Close()
	require.Eventually(t, func() bool { return tc.Info().Active == 0 }, 3*time.Second, 10*time.Millisecond)
	assert.Eventually(t, func() bool { return processGone(t, pidFile) }, 3*time.Second, 10*time.Millisecond, "ffmpeg is killed")
}

// TestTranscodeHeadThenGet mimics Jellyfin's tuner: HEAD, then GET on the
// same keep-alive connection.
func TestTranscodeHeadThenGet(t *testing.T) {
	_, app, store := setup(t)
	tc, _ := liveTranscoder(t)
	srv := httptest.NewServer(NewServer(store, app, WithTranscoder(tc)))
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1}, Timeout: 5 * time.Second}

	head, err := client.Head(srv.URL + "/transcode/a1")
	require.NoError(t, err)
	_ = head.Body.Close()
	assert.Equal(t, http.StatusOK, head.StatusCode)
	assert.Equal(t, "video/mp2t", head.Header.Get("Content-Type"))
	assert.Equal(t, 0, tc.Info().Active, "HEAD starts no transcode")

	resp, err := client.Get(srv.URL + "/transcode/a1")
	require.NoError(t, err, "GET on the reused connection gets a response")
	_, err = io.ReadFull(resp.Body, make([]byte, 64*1024))
	require.NoError(t, err)
	assert.Equal(t, 1, tc.Info().Sessions[0].Viewers, "no phantom viewer from the HEAD")
	_ = resp.Body.Close()
	assert.Eventually(t, func() bool { return tc.Info().Active == 0 }, 3*time.Second, 10*time.Millisecond)
}
