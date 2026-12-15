package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/logbook"
)

func TestLogEndpoints(t *testing.T) {
	book, err := logbook.Open(t.Context(), filepath.Join(t.TempDir(), "logs.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = book.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { book.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	log := slog.New(book.Handler(slog.NewTextHandler(io.Discard, nil)))
	log.Info("serving")
	log.Error("transcode failed", "name", "Fox 5")

	srv := NewServer(&catalog.Store{}, &fakeApp{}, WithLogbook(book))
	var page logbook.Page
	require.Eventually(t, func() bool {
		rec := do(t, srv, http.MethodGet, "/api/logs", "")
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		return len(page.Entries) == 2
	}, 5*time.Second, 10*time.Millisecond)

	rec := do(t, srv, http.MethodGet, "/api/logs?level=error", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"level":"ERROR"`)
	assert.NotContains(t, rec.Body.String(), "serving")
	assert.Equal(t, http.StatusBadRequest, do(t, srv, http.MethodGet, "/api/logs?level=loud", "").Code)

	rec = do(t, srv, http.MethodGet, "/api/logs/retention", "")
	assert.JSONEq(t, `{"regularHours":6,"errorDays":7,"defaults":{"regularHours":6,"errorDays":7}}`, rec.Body.String())

	rec = do(t, srv, http.MethodPut, "/api/logs/retention", `{"regularHours":12,"errorDays":30}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"regularHours":12,"errorDays":30,"defaults":{"regularHours":6,"errorDays":7}}`, rec.Body.String())
	assert.Equal(t, http.StatusBadRequest, do(t, srv, http.MethodPut, "/api/logs/retention", `{"regularHours":0,"errorDays":30}`).Code)

	rec = do(t, srv, http.MethodDelete, "/api/logs/retention", "")
	assert.JSONEq(t, `{"regularHours":6,"errorDays":7,"defaults":{"regularHours":6,"errorDays":7}}`, rec.Body.String())

	require.Equal(t, http.StatusNoContent, do(t, srv, http.MethodDelete, "/api/logs", "").Code)
	rec = do(t, srv, http.MethodGet, "/api/logs", "")
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	assert.Empty(t, page.Entries)
}

func TestLogEndpointsDisabled(t *testing.T) {
	srv := NewServer(&catalog.Store{}, &fakeApp{})
	assert.Equal(t, http.StatusNotFound, do(t, srv, http.MethodGet, "/api/logs", "").Code)
}
