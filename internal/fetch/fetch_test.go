package fetch

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readAll(t *testing.T, path string) string {
	t.Helper()
	rc, err := Open(path)
	require.NoError(t, err)
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	require.NoError(t, err)
	return string(b)
}

func TestCacheConditionalAndStale(t *testing.T) {
	var hits, notModified atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c, err := New(t.TempDir())
	require.NoError(t, err)
	c.now = func() time.Time { return now }
	ctx := context.Background()

	path, err := c.Get(ctx, srv.URL, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, "hello", readAll(t, path))

	// Fresh: no request.
	_, err = c.Get(ctx, srv.URL, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, int32(1), hits.Load())

	// Stale: conditional request answered with 304.
	now = now.Add(2 * time.Hour)
	_, err = c.Get(ctx, srv.URL, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, int32(1), notModified.Load())

	// Upstream down: the cached copy is still served.
	now = now.Add(2 * time.Hour)
	fail.Store(true)
	path, err = c.Get(ctx, srv.URL, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, "hello", readAll(t, path))

	// Never fetched and down: error.
	_, err = c.Get(ctx, srv.URL+"/other", time.Hour)
	require.Error(t, err)
}

func TestOpenGzip(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte("<tv/>"))
	require.NoError(t, gz.Close())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	c, err := New(t.TempDir())
	require.NoError(t, err)
	path, err := c.Get(context.Background(), srv.URL+"/guide.xml.gz", 0)
	require.NoError(t, err)
	assert.Equal(t, "<tv/>", readAll(t, path))
}

func TestContentEncodingGzip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "gzip", r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte("#EXTM3U"))
		_ = gz.Close()
	}))
	defer srv.Close()

	c, err := New(t.TempDir())
	require.NoError(t, err)
	path, err := c.Get(context.Background(), srv.URL, 0)
	require.NoError(t, err)
	assert.Equal(t, "#EXTM3U", readAll(t, path))
}
