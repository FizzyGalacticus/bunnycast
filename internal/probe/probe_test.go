package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
)

const master = `#EXTM3U
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360,CODECS="avc1.4d401e,mp4a.40.2"
low.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,CODECS="avc1.640028,mp4a.40.2"
high.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=3000000,RESOLUTION=1920x1080,CODECS="avc1.64001f"
mid.m3u8
`

func server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(master)) })
	mux.HandleFunc("/media.m3u8", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nseg1.ts\n"))
	})
	mux.HandleFunc("/empty.m3u8", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("#EXTM3U\n")) })
	mux.HandleFunc("/stream.ts", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte{0x47, 0x40, 0x00}) })
	mux.HandleFunc("/needs-ref", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "https://site/" || r.Header.Get("User-Agent") != "Custom" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(master))
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestProbe(t *testing.T) {
	srv := server(t)
	p := New(WithTimeout(300 * time.Millisecond))
	ctx := context.Background()

	r := p.Probe(ctx, Target{URL: srv.URL + "/master.m3u8"})
	assert.Equal(t, catalog.StatusOnline, r.Status)
	assert.Equal(t, 1080, r.Height)
	assert.Equal(t, "avc1.640028,mp4a.40.2", r.Codecs, "highest bandwidth wins a resolution tie")
	assert.False(t, r.CheckedAt.IsZero())

	r = p.Probe(ctx, Target{URL: srv.URL + "/media.m3u8"})
	assert.Equal(t, catalog.StatusOnline, r.Status)
	assert.Zero(t, r.Height)

	assert.Equal(t, catalog.StatusOffline, p.Probe(ctx, Target{URL: srv.URL + "/empty.m3u8"}).Status)
	assert.Equal(t, catalog.StatusOnline, p.Probe(ctx, Target{URL: srv.URL + "/stream.ts"}).Status)
	assert.Equal(t, catalog.StatusOffline, p.Probe(ctx, Target{URL: srv.URL + "/missing"}).Status)
	assert.Equal(t, catalog.StatusOffline, p.Probe(ctx, Target{URL: srv.URL + "/slow"}).Status)
	assert.Equal(t, catalog.StatusOffline, p.Probe(ctx, Target{URL: "http://127.0.0.1:1/x"}).Status)
	assert.Equal(t, catalog.StatusOffline, p.Probe(ctx, Target{URL: srv.URL + "/needs-ref"}).Status)

	r = p.Probe(ctx, Target{URL: srv.URL + "/needs-ref", Referrer: "https://site/", UserAgent: "Custom"})
	assert.Equal(t, catalog.StatusOnline, r.Status)
}

func TestRun(t *testing.T) {
	srv := server(t)
	p := New()
	targets := []Target{
		{ID: "a", URL: srv.URL + "/master.m3u8"},
		{ID: "b", URL: srv.URL + "/missing"},
		{ID: "c", URL: srv.URL + "/stream.ts"},
	}
	var mu sync.Mutex
	got := map[string]string{}
	p.Run(context.Background(), targets, 2, func(tg Target, r catalog.ProbeResult) {
		mu.Lock()
		defer mu.Unlock()
		got[tg.ID] = r.Status
	})
	assert.Equal(t, map[string]string{"a": "online", "b": "offline", "c": "online"}, got)
}

func TestSplitAttrs(t *testing.T) {
	assert.Equal(t, []string{`A=1`, `CODECS="x,y"`, `B=2`}, splitAttrs(`A=1,CODECS="x,y",B=2`))
}
