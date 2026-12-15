package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/sources"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseConfig(t *testing.T) {
	cfg, err := parseConfig(nil, env(nil), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, ":8080", cfg.addr)
	assert.Equal(t, "data", cfg.dataDir)
	assert.Equal(t, 12*time.Hour, cfg.refreshInterval)
	assert.Equal(t, "none", cfg.transcodeHW)
	assert.Equal(t, 6*time.Hour, cfg.logRetention)
	assert.Equal(t, 7*24*time.Hour, cfg.errorRetention)

	cfg, err = parseConfig([]string{"-addr", ":9000"}, env(map[string]string{
		"BUNNYCAST_ADDR":         ":7000",
		"BUNNYCAST_DATA_DIR":     "/data",
		"BUNNYCAST_TRANSCODE_HW": "vaapi",
		"BUNNYCAST_LOG_LEVEL":    "debug",
	}), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, ":9000", cfg.addr, "flags beat the environment")
	assert.Equal(t, "/data", cfg.dataDir)
	assert.Equal(t, "vaapi", cfg.transcodeHW)
	assert.Equal(t, slog.LevelDebug, cfg.logLevel)
}

func TestParseConfigErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"short refresh":  {"-refresh-interval", "1s"},
		"bad hw":         {"-transcode-hw", "nvenc"},
		"bad base url":   {"-base-url", "ftp://x"},
		"bad log format": {"-log-format", "xml"},
		"stray argument": {"extra"},
		"no sessions":    {"-transcode-sessions", "0"},
		"tiny retention": {"-log-retention", "5m"},
	} {
		_, err := parseConfig(args, env(nil), io.Discard)
		assert.Error(t, err, name)
	}
	_, err := parseConfig(nil, env(map[string]string{"BUNNYCAST_PROBE_TIMEOUT": "soon"}), io.Discard)
	assert.ErrorContains(t, err, "BUNNYCAST_PROBE_TIMEOUT")
}

func TestHealthURL(t *testing.T) {
	assert.Equal(t, "http://127.0.0.1:8080/healthz", config{addr: ":8080"}.healthURL())
	assert.Equal(t, "http://10.0.0.2:81/healthz", config{addr: "10.0.0.2:81"}.healthURL())
	assert.Equal(t, "http://[::1]:9/healthz", config{addr: "[::1]:9"}.healthURL())
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"-version"}, env(nil), &out, io.Discard))
	assert.Equal(t, "dev\n", out.String())
}

// TestServe starts the whole application against an unreachable iptv-org
// API and no enabled network, checks it answers, and shuts down cleanly.
func TestServe(t *testing.T) {
	builtinSources = func() []catalog.Source {
		return []catalog.Source{{ID: "local", Name: "Local", Kind: catalog.KindM3U, URL: "http://127.0.0.1:1/list.m3u", Enabled: true}}
	}
	t.Cleanup(func() { builtinSources = sources.Builtins })

	cfg, err := parseConfig([]string{
		"-data-dir", t.TempDir(),
		"-iptv-org-api", "http://127.0.0.1:1",
	}, env(nil), io.Discard)
	require.NoError(t, err)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, ln, slog.New(slog.DiscardHandler)) }()

	base := "http://" + ln.Addr().String()
	require.Eventually(t, func() bool {
		resp, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, healthcheck(context.Background(), base+"/healthz"))

	resp, err := http.Get(base + "/api/sources")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Contains(t, string(body), `"id":"local"`)

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not stop")
	}
}
