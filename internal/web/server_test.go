package web

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/aggregator"
	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
)

type fakeApp struct {
	guidePath     string
	guideRequests int
	refreshed     [][]string
	busy          bool
	baseURL       string
	mode          string
}

func (f *fakeApp) Status() aggregator.Status { return aggregator.Status{} }
func (f *fakeApp) Lineup(context.Context) ([]aggregator.LineupItem, error) {
	return nil, nil
}

func (f *fakeApp) WritePlaylist(_ context.Context, w io.Writer, baseURL, mode string) error {
	f.baseURL, f.mode = baseURL, mode
	switch mode {
	case "bogus":
		return aggregator.ErrStreamMode
	case "transcode":
		return aggregator.ErrNoTranscoder
	}
	_, err := io.WriteString(w, "#EXTM3U\n")
	return err
}
func (f *fakeApp) GuidePath() string { return f.guidePath }
func (f *fakeApp) StreamChannel(_ context.Context, id string) (catalog.Channel, error) {
	if id == "a1" {
		return catalog.Channel{ID: "a1", URL: "http://upstream/a1.m3u8", Referrer: "http://ref/"}, nil
	}
	return catalog.Channel{}, catalog.ErrNotFound
}

type fakeTranscoder struct {
	available bool
	err       error
	writeErr  error
	got       transcode.Target
	gotKey    string
}

func (f *fakeTranscoder) Stream(_ context.Context, w io.Writer, key string, t transcode.Target) error {
	f.got, f.gotKey = t, key
	if f.err != nil {
		return f.err
	}
	_, f.writeErr = w.Write([]byte("TS"))
	return f.writeErr
}

func (f *fakeTranscoder) Info() transcode.Info {
	return transcode.Info{Available: f.available, HW: "vaapi", MaxSessions: 2}
}

func TestTranscodeEndpoint(t *testing.T) {
	_, app, store := setup(t)
	tr := &fakeTranscoder{}
	s := NewServer(store, app, WithTranscoder(tr))
	assert.Equal(t, http.StatusServiceUnavailable, do(t, s, "GET", "/transcode/a1", "").Code, "ffmpeg missing")

	tr.available = true
	rec := do(t, s, "GET", "/transcode/a1", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "video/mp2t", rec.Header().Get("Content-Type"))
	assert.Equal(t, "TS", rec.Body.String())
	assert.True(t, rec.Flushed, "chunks are flushed through the middleware")
	require.NoError(t, tr.writeErr)
	assert.Equal(t, transcode.Target{URL: "http://upstream/a1.m3u8", Referrer: "http://ref/"}, tr.got)
	assert.Equal(t, "a1", tr.gotKey, "sessions are shared per channel")

	assert.Equal(t, http.StatusNotFound, do(t, s, "GET", "/transcode/zz", "").Code)
	tr.err = transcode.ErrBusy
	assert.Equal(t, http.StatusServiceUnavailable, do(t, s, "GET", "/transcode/a1", "").Code)
	// HEAD answers without starting a transcode.
	tr.got = transcode.Target{}
	rec = do(t, s, http.MethodHead, "/transcode/a1", "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "video/mp2t", rec.Header().Get("Content-Type"))
	assert.Empty(t, tr.got.URL, "HEAD must not start ffmpeg")
	assert.Equal(t, http.StatusNotFound, do(t, s, http.MethodHead, "/transcode/nope", "").Code)

	tr.err = transcode.ErrNoOutput
	assert.Equal(t, http.StatusGatewayTimeout, do(t, s, "GET", "/transcode/a1", "").Code)
	tr.err = io.ErrUnexpectedEOF
	assert.Equal(t, http.StatusBadGateway, do(t, s, "GET", "/transcode/a1", "").Code)

	assert.Contains(t, do(t, s, "GET", "/api/status", "").Body.String(), `"transcode":{"available":true,"hw":"vaapi"`)
}

func (f *fakeApp) RequestRefresh(ids []string) error {
	if f.busy {
		return aggregator.ErrBusy
	}
	f.refreshed = append(f.refreshed, ids)
	return nil
}
func (f *fakeApp) RequestGuide() { f.guideRequests++ }
func (f *fakeApp) StartCheck(_ context.Context, ids []string) (int, error) {
	if f.busy {
		return 0, aggregator.ErrBusy
	}
	return len(ids), nil
}

func (f *fakeApp) AddSource(_ context.Context, ns aggregator.NewSource) (catalog.Source, error) {
	return catalog.Source{ID: "custom-1", Name: ns.Name}, nil
}

func (f *fakeApp) Settings(context.Context) (aggregator.Settings, error) {
	return aggregator.Settings{StartNumber: 1, StreamMode: aggregator.StreamDirect}, nil
}

func (f *fakeApp) SaveSettings(_ context.Context, st aggregator.Settings) (aggregator.Settings, error) {
	return st, nil
}

func setup(t *testing.T) (*Server, *fakeApp, *catalog.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := catalog.Open(ctx, filepath.Join(dir, "db.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	src := catalog.Source{ID: "a", Name: "Alpha", Provider: "Alpha", Kind: catalog.KindM3U, URL: "http://a", Enabled: true}
	require.NoError(t, store.SyncBuiltins(ctx, []catalog.Source{src}))
	require.NoError(t, store.ReplaceSource(ctx, src, []catalog.Channel{
		{ID: "a1", Name: "News", URL: "http://upstream/a1.m3u8", Languages: []string{"spa"}, LanguageNames: []string{"Spanish"}, Quality: "720p", Height: 720},
		{ID: "a2", Name: "Sports", URL: "http://upstream/a2.m3u8", Languages: []string{"eng"}, LanguageNames: []string{"English"}},
		{ID: "a3", Name: "Late", URL: "http://upstream/a3.m3u8", Categories: []string{"xxx"}},
	}))
	app := &fakeApp{guidePath: filepath.Join(dir, "guide.xml.gz")}
	return NewServer(store, app, WithVersion("test")), app, store
}

func do(t *testing.T, h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSearchAndFacets(t *testing.T) {
	s, _, _ := setup(t)

	rec := do(t, s, "GET", "/api/channels?q=spanish", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var page catalog.Page
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, "a1", page.Items[0].ID)

	rec = do(t, s, "GET", "/api/channels?language=eng,spa&quality=Unknown", "")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, "a2", page.Items[0].ID)

	rec = do(t, s, "GET", "/api/facets", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"Spanish"`)
	assert.Contains(t, rec.Body.String(), `"adult":1`)
	assert.NotContains(t, rec.Body.String(), `"xxx"`)
	assert.Contains(t, do(t, s, "GET", "/api/facets?nsfw=1", "").Body.String(), `"xxx"`)

	for _, query := range []string{"nsfw=only", "q=adult"} {
		rec = do(t, s, "GET", "/api/channels?"+query, "")
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		require.Len(t, page.Items, 1, query)
		assert.Equal(t, "a3", page.Items[0].ID, query)
	}

	assert.Equal(t, http.StatusOK, do(t, s, "GET", "/api/channels/a1", "").Code)
	assert.Equal(t, http.StatusNotFound, do(t, s, "GET", "/api/channels/zz", "").Code)
	assert.Equal(t, http.StatusNotFound, do(t, s, "GET", "/api/nope", "").Code)
}

func TestLineupEndpoints(t *testing.T) {
	s, app, store := setup(t)
	ctx := context.Background()

	rec := do(t, s, "POST", "/api/lineup", `{"ids":["a1","a2"]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"added":2}`, rec.Body.String())

	assert.Equal(t, http.StatusNoContent, do(t, s, "PUT", "/api/lineup/order", `{"ids":["a2"]}`).Code)
	assert.Equal(t, http.StatusNoContent, do(t, s, "PUT", "/api/lineup/a1", `{"name":"Noticias","number":7}`).Code)
	assert.Equal(t, http.StatusNotFound, do(t, s, "PUT", "/api/lineup/zz", `{}`).Code)
	assert.Equal(t, http.StatusBadRequest, do(t, s, "PUT", "/api/lineup/a1", `{"number":-1}`).Code)
	assert.Equal(t, http.StatusBadRequest, do(t, s, "PUT", "/api/lineup/a1", `{"bogus":1}`).Code)

	entries, err := store.Lineup(ctx, 1)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "a2", entries[0].Channel.ID)
	assert.Equal(t, "Noticias", entries[1].Name())

	assert.Equal(t, http.StatusNoContent, do(t, s, "POST", "/api/lineup/remove", `{"ids":["a2"]}`).Code)
	assert.Equal(t, 4, app.guideRequests, "every lineup change asks for a guide rebuild")
}

func TestSourceEndpoints(t *testing.T) {
	s, app, _ := setup(t)

	rec := do(t, s, "GET", "/api/sources", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"id":"a"`)

	assert.Equal(t, http.StatusNoContent, do(t, s, "PATCH", "/api/sources/a", `{"enabled":true}`).Code)
	assert.Equal(t, [][]string{{"a"}}, app.refreshed, "enabling a source loads it")
	assert.Equal(t, http.StatusBadRequest, do(t, s, "PATCH", "/api/sources/a", `{}`).Code)
	assert.Equal(t, http.StatusNotFound, do(t, s, "PATCH", "/api/sources/zz", `{"enabled":false}`).Code)
	assert.Equal(t, http.StatusBadRequest, do(t, s, "DELETE", "/api/sources/a", "").Code)
	assert.Equal(t, http.StatusNotFound, do(t, s, "DELETE", "/api/sources/zz", "").Code)
	assert.Equal(t, http.StatusCreated, do(t, s, "POST", "/api/sources", `{"name":"Mine","url":"http://m"}`).Code)

	assert.Equal(t, http.StatusAccepted, do(t, s, "POST", "/api/refresh", "").Code)
	app.busy = true
	assert.Equal(t, http.StatusConflict, do(t, s, "POST", "/api/refresh", `{"sources":["a"]}`).Code)
	assert.Equal(t, http.StatusConflict, do(t, s, "POST", "/api/check", "").Code)
}

func TestOutputs(t *testing.T) {
	s, app, _ := setup(t)

	rec := do(t, s, "GET", "/playlist.m3u", "", "X-Forwarded-Proto", "https", "X-Forwarded-Host", "tv.example, proxy")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "#EXTM3U\n", rec.Body.String())
	assert.Equal(t, "https://tv.example", app.baseURL)
	assert.Empty(t, app.mode)

	rec = do(t, s, "GET", "/playlist.m3u8?mode=redirect", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "redirect", app.mode)
	for _, mode := range []string{"bogus", "transcode"} {
		rec = do(t, s, "GET", "/playlist.m3u?mode="+mode, "")
		assert.Equal(t, http.StatusBadRequest, rec.Code, mode)
		assert.NotContains(t, rec.Body.String(), "#EXTM3U", "no partial playlist")
	}

	// Before the first build.
	assert.Equal(t, http.StatusServiceUnavailable, do(t, s, "GET", "/guide.xml", "").Code)

	f, err := os.Create(app.guidePath)
	require.NoError(t, err)
	gz := gzip.NewWriter(f)
	_, _ = gz.Write([]byte("<tv></tv>"))
	require.NoError(t, gz.Close())
	require.NoError(t, f.Close())

	rec = do(t, s, "GET", "/guide.xml", "")
	assert.Equal(t, "<tv></tv>", rec.Body.String())
	assert.Empty(t, rec.Header().Get("Content-Encoding"))

	rec = do(t, s, "GET", "/guide.xml", "", "Accept-Encoding", "br, gzip")
	assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
	zr, err := gzip.NewReader(rec.Body)
	require.NoError(t, err)
	b, _ := io.ReadAll(zr)
	assert.Equal(t, "<tv></tv>", string(b))

	rec = do(t, s, "GET", "/guide.xml.gz", "")
	assert.Equal(t, "application/gzip", rec.Header().Get("Content-Type"))

	rec = do(t, s, "GET", "/stream/a1", "")
	assert.Equal(t, http.StatusFound, rec.Code)
	assert.Equal(t, "http://upstream/a1.m3u8", rec.Header().Get("Location"))
	assert.Equal(t, http.StatusNotFound, do(t, s, "GET", "/stream/zz", "").Code)
}

func TestUIAndHealth(t *testing.T) {
	s, _, _ := setup(t)
	rec := do(t, s, "GET", "/", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `<script type="module" src="js/app.js">`)
	assert.Contains(t, rec.Header().Get("Content-Security-Policy"), "script-src 'self'")

	assert.Equal(t, http.StatusOK, do(t, s, "GET", "/js/app.js", "").Code)
	assert.Equal(t, "ok\n", do(t, s, "GET", "/healthz", "").Body.String())

	rec = do(t, s, "GET", "/api/status", "")
	assert.Contains(t, rec.Body.String(), `"version":"test"`)
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"gzip": true, "deflate, gzip;q=0.5": true, "gzip;q=0": false, "br": false, "": false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", header)
		assert.Equal(t, want, acceptsGzip(r), header)
	}
}
