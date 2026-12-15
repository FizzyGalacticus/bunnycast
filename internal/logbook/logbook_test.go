package logbook

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func open(t *testing.T, opts ...Option) *Book {
	t.Helper()
	b, err := Open(t.Context(), filepath.Join(t.TempDir(), "logs.db"), opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// start runs the writer until the test ends.
func start(t *testing.T, b *Book) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		b.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func waitFor(t *testing.T, b *Book, q Query, n int) Page {
	t.Helper()
	var page Page
	require.Eventually(t, func() bool {
		var err error
		page, err = b.Query(context.Background(), q)
		require.NoError(t, err)
		return len(page.Entries) >= n
	}, 5*time.Second, 10*time.Millisecond)
	return page
}

func TestHandlerRecordsAndPassesThrough(t *testing.T) {
	b := open(t)
	start(t, b)

	var out captureHandler
	log := slog.New(b.Handler(&out)).With("channel", "c1").WithGroup("req")
	log.Info("transcode started", "url", "http://x/", "err", nil)
	log.Error("transcode failed", slog.Group("ffmpeg", "code", 8), "err", errors.New("boom"))

	page := waitFor(t, b, Query{}, 2)
	assert.Equal(t, 2, out.n, "records still reach the wrapped handler")
	require.Len(t, page.Entries, 2)

	failed := page.Entries[0]
	assert.Equal(t, "transcode failed", failed.Message)
	assert.Equal(t, slog.LevelError, failed.Level)
	assert.Equal(t, []Attr{{"channel", "c1"}, {"req.ffmpeg.code", "8"}, {"req.err", "boom"}}, failed.Attrs)
	assert.Equal(t, []Attr{{"channel", "c1"}, {"req.url", "http://x/"}}, page.Entries[1].Attrs, "nil values are skipped")
	assert.Equal(t, Counts{Regular: 1, Errors: 1}, page.Counts)
}

func TestQueryFilters(t *testing.T) {
	b := open(t)
	start(t, b)
	log := slog.New(b.Handler(slog.NewTextHandler(io.Discard, nil)))
	for i := range 5 {
		log.Info("tick", "i", i)
	}
	log.Warn("slow source", "name", "Fox 5")
	log.Error("transcode failed", "name", "BBC News")
	waitFor(t, b, Query{}, 7)

	errs, err := b.Query(t.Context(), Query{MinLevel: slog.LevelError})
	require.NoError(t, err)
	require.Len(t, errs.Entries, 1)
	assert.Equal(t, "transcode failed", errs.Entries[0].Message)

	warn, err := b.Query(t.Context(), Query{MinLevel: slog.LevelWarn})
	require.NoError(t, err)
	assert.Len(t, warn.Entries, 2)

	text, err := b.Query(t.Context(), Query{Text: "fox"})
	require.NoError(t, err)
	require.Len(t, text.Entries, 1, "text matches attribute values, ignoring case")
	assert.Equal(t, "slow source", text.Entries[0].Message)

	first, err := b.Query(t.Context(), Query{Limit: 3})
	require.NoError(t, err)
	require.Len(t, first.Entries, 3)
	assert.True(t, first.More)
	rest, err := b.Query(t.Context(), Query{Limit: 10, Before: first.Entries[2].ID})
	require.NoError(t, err)
	assert.Len(t, rest.Entries, 4)
	assert.False(t, rest.More)
}

func TestPruneByRetentionAndCap(t *testing.T) {
	b := open(t, WithMaxRows(3))
	ctx := t.Context()
	now := time.Now()
	var batch []Entry
	for i := range 5 {
		batch = append(batch, Entry{Time: now.Add(-time.Duration(i) * time.Minute), Level: slog.LevelInfo, Message: "recent"})
	}
	batch = append(batch,
		Entry{Time: now.Add(-7 * time.Hour), Level: slog.LevelWarn, Message: "old warning"},
		Entry{Time: now.Add(-2 * 24 * time.Hour), Level: slog.LevelError, Message: "old error"},
		Entry{Time: now.Add(-8 * 24 * time.Hour), Level: slog.LevelError, Message: "expired error"},
	)
	require.NoError(t, b.insert(ctx, batch))

	b.pruneNow(ctx)
	page, err := b.Query(ctx, Query{MinLevel: slog.LevelDebug})
	require.NoError(t, err)
	assert.Equal(t, Counts{Regular: 3, Errors: 1}, page.Counts)
	for _, e := range page.Entries {
		assert.NotContains(t, []string{"old warning", "expired error"}, e.Message)
	}

	// A shorter error retention prunes the remaining error.
	_, err = b.SetRetention(ctx, Retention{Regular: time.Hour, Errors: 24 * time.Hour})
	require.NoError(t, err)
	b.pruneNow(ctx)
	page, err = b.Query(ctx, Query{MinLevel: slog.LevelError})
	require.NoError(t, err)
	assert.Empty(t, page.Entries)
}

func TestClear(t *testing.T) {
	b := open(t)
	ctx := t.Context()
	require.NoError(t, b.insert(ctx, []Entry{
		{Time: time.Now(), Level: slog.LevelInfo, Message: "a"},
		{Time: time.Now(), Level: slog.LevelError, Message: "b"},
	}))
	require.NoError(t, b.Clear(ctx))
	page, err := b.Query(ctx, Query{MinLevel: slog.LevelDebug})
	require.NoError(t, err)
	assert.Empty(t, page.Entries)
	assert.Equal(t, Counts{}, page.Counts)
}

func TestRetentionSettings(t *testing.T) {
	defaults := Retention{Regular: 2 * time.Hour, Errors: 48 * time.Hour}
	b := open(t, WithDefaults(defaults))
	ctx := t.Context()

	r, err := b.Retention(ctx)
	require.NoError(t, err)
	assert.Equal(t, defaults, r)

	_, err = b.SetRetention(ctx, Retention{Regular: time.Minute, Errors: 48 * time.Hour})
	require.Error(t, err)

	want := Retention{Regular: 12 * time.Hour, Errors: 30 * 24 * time.Hour}
	_, err = b.SetRetention(ctx, want)
	require.NoError(t, err)
	r, err = b.Retention(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, r)

	r, err = b.ResetRetention(ctx)
	require.NoError(t, err)
	assert.Equal(t, defaults, r)
	r, err = b.Retention(ctx)
	require.NoError(t, err)
	assert.Equal(t, defaults, r)
}

// TestLoggingNeverBlocks checks that a stalled writer drops records rather
// than slowing the code that logs.
func TestLoggingNeverBlocks(t *testing.T) {
	b := open(t)
	// No Run: nothing drains the queue.
	log := slog.New(b.Handler(slog.NewTextHandler(io.Discard, nil)))
	began := time.Now()
	for i := range queueSize * 3 {
		log.Info("flood", "i", i)
	}
	assert.Less(t, time.Since(began), 5*time.Second)
	assert.Equal(t, int64(queueSize*2), b.dropped.Load())

	// The writer catches up and notes the drop.
	start(t, b)
	page := waitFor(t, b, Query{Text: "dropped", MinLevel: slog.LevelWarn}, 1)
	assert.Equal(t, []Attr{{"dropped", "16384"}}, page.Entries[0].Attrs)
}

func BenchmarkHandle(b *testing.B) {
	book, err := Open(b.Context(), filepath.Join(b.TempDir(), "logs.db"))
	require.NoError(b, err)
	defer func() { _ = book.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { book.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	log := slog.New(book.Handler(slog.NewTextHandler(io.Discard, nil))).With("channel", "c1", "name", "Fox 5")
	b.ReportAllocs()
	for b.Loop() {
		log.Warn("ffmpeg", "msg", "Packet corrupt (stream = 0, dts = 1234)")
	}
}

type captureHandler struct{ n int }

func (c *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (c *captureHandler) Handle(context.Context, slog.Record) error {
	c.n++
	return nil
}
func (c *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *captureHandler) WithGroup(string) slog.Handler      { return c }
