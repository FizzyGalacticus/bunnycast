// Package logbook keeps the application's recent log records in SQLite so
// they can be read in the web UI. Routine records are kept for hours,
// errors for days.
//
// Logging never waits on the database: a record is handed to a background
// writer through a buffered queue, and dropped (and counted) if the queue
// is full, so a slow disk can never stall a transcode or a request.
package logbook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync/atomic"
	"time"

	// Pure-Go SQLite driver, so the binary stays static and CGO-free.
	_ "modernc.org/sqlite"
)

const (
	// queueSize is how many records may wait for the writer before new
	// ones are dropped.
	queueSize = 8192
	// batchSize bounds the records written in one transaction.
	batchSize = 512
	// pruneEvery is how often expired records are deleted.
	pruneEvery = 5 * time.Minute
	// retentionKey stores the retention chosen in the UI.
	retentionKey = "retention"
)

// Retention limits.
const (
	MinRetention = time.Hour
	MaxRetention = 365 * 24 * time.Hour
)

// Retention is how long records are kept: errors for Errors, everything
// else for Regular.
type Retention struct {
	Regular time.Duration
	Errors  time.Duration
}

// Validate reports whether both durations are within the limits.
func (r Retention) Validate() error {
	var errs []error
	for name, d := range map[string]time.Duration{"regular": r.Regular, "error": r.Errors} {
		if d < MinRetention || d > MaxRetention {
			errs = append(errs, fmt.Errorf("%s log retention must be between %s and %s, got %s", name, MinRetention, MaxRetention, d))
		}
	}
	return errors.Join(errs...)
}

// DefaultRetention keeps routine records for 6 hours and errors for 7 days.
var DefaultRetention = Retention{Regular: 6 * time.Hour, Errors: 7 * 24 * time.Hour}

// Option configures a Book.
type Option func(*Book)

// WithDefaults sets the retention used until one is saved.
func WithDefaults(r Retention) Option {
	return func(b *Book) { b.defaults = r }
}

// WithMaxRows caps the records of each kind (routine, error) kept, however
// recent, so a flood of log lines cannot fill the disk.
func WithMaxRows(n int) Option {
	return func(b *Book) { b.maxRows = max(n, 1) }
}

// WithLogger sets where the book reports its own failures. It must not be
// a logger that writes to this book.
func WithLogger(l *slog.Logger) Option {
	return func(b *Book) { b.logger = l }
}

// Book stores log records.
type Book struct {
	db       *sql.DB
	queue    chan Entry
	prune    chan struct{}
	dropped  atomic.Int64
	defaults Retention
	maxRows  int
	logger   *slog.Logger
}

// Open opens (creating if needed) the log database at path.
func Open(ctx context.Context, path string, opts ...Option) (*Book, error) {
	q := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "temp_store(MEMORY)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// One connection: the writer and the occasional UI read take turns,
	// and SQLite would serialize the writes anyway.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("logbook: %w", err)
	}

	b := &Book{
		db:       db,
		queue:    make(chan Entry, queueSize),
		prune:    make(chan struct{}, 1),
		defaults: DefaultRetention,
		maxRows:  100_000,
		logger:   slog.New(slog.DiscardHandler),
	}
	for _, opt := range opts {
		opt(b)
	}
	return b, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS logs (
	id    INTEGER PRIMARY KEY,
	ts    INTEGER NOT NULL,
	level INTEGER NOT NULL,
	msg   TEXT NOT NULL,
	attrs TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS logs_level ON logs(level, id);
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Close closes the database. Call it after Run has returned.
func (b *Book) Close() error {
	return b.db.Close()
}

// Handler returns a slog.Handler that passes every record to next and
// also keeps it in the book.
func (b *Book) Handler(next slog.Handler) slog.Handler {
	return &handler{next: next, book: b}
}

// enqueue hands a record to the writer without ever blocking.
func (b *Book) enqueue(e Entry) {
	select {
	case b.queue <- e:
	default:
		b.dropped.Add(1)
	}
}

// Run writes queued records and prunes expired ones until ctx is canceled,
// then writes whatever is still queued.
func (b *Book) Run(ctx context.Context) {
	b.pruneNow(ctx)
	tick := time.NewTicker(pruneEvery)
	defer tick.Stop()

	batch := make([]Entry, 0, batchSize)
	for {
		select {
		case <-ctx.Done():
			b.drain(context.WithoutCancel(ctx), batch)
			return
		case e := <-b.queue:
			// Take whatever else is already waiting, so a burst becomes
			// one transaction rather than hundreds.
			batch = append(batch[:0], e)
			batch = b.fill(batch)
			b.write(ctx, batch)
		case <-tick.C:
			b.pruneNow(ctx)
		case <-b.prune:
			b.pruneNow(ctx)
		}
	}
}

func (b *Book) fill(batch []Entry) []Entry {
	for len(batch) < batchSize {
		select {
		case e := <-b.queue:
			batch = append(batch, e)
		default:
			return batch
		}
	}
	return batch
}

func (b *Book) drain(ctx context.Context, batch []Entry) {
	for {
		batch = b.fill(batch[:0])
		if len(batch) == 0 {
			return
		}
		b.write(ctx, batch)
	}
}

func (b *Book) write(ctx context.Context, batch []Entry) {
	if err := b.insert(ctx, batch); err != nil && ctx.Err() == nil {
		b.logger.Warn("logbook: write failed", "records", len(batch), "err", err)
	}
}

func (b *Book) insert(ctx context.Context, batch []Entry) error {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO logs (ts, level, msg, attrs) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	if n := b.dropped.Swap(0); n > 0 {
		e := Entry{Time: time.Now(), Level: slog.LevelWarn, Message: "log records dropped: the log writer fell behind", Attrs: []Attr{{Key: "dropped", Value: fmt.Sprint(n)}}}
		batch = append(batch, e)
	}
	for _, e := range batch {
		attrs := ""
		if len(e.Attrs) > 0 {
			raw, err := json.Marshal(e.Attrs)
			if err != nil {
				return err
			}
			attrs = string(raw)
		}
		if _, err := stmt.ExecContext(ctx, e.Time.UnixMilli(), int(e.Level), e.Message, attrs); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pruneNow deletes records past their retention, and the oldest beyond
// the row cap.
func (b *Book) pruneNow(ctx context.Context) {
	r, err := b.Retention(ctx)
	if err != nil {
		b.logger.Warn("logbook: read retention", "err", err)
		r = b.defaults
	}
	now := time.Now()
	stmts := []struct {
		query string
		args  []any
	}{
		{`DELETE FROM logs WHERE level < ? AND ts < ?`, []any{int(slog.LevelError), now.Add(-r.Regular).UnixMilli()}},
		{`DELETE FROM logs WHERE level >= ? AND ts < ?`, []any{int(slog.LevelError), now.Add(-r.Errors).UnixMilli()}},
		{`DELETE FROM logs WHERE level < ? AND id <= (SELECT id FROM logs WHERE level < ? ORDER BY id DESC LIMIT 1 OFFSET ?)`,
			[]any{int(slog.LevelError), int(slog.LevelError), b.maxRows}},
		{`DELETE FROM logs WHERE level >= ? AND id <= (SELECT id FROM logs WHERE level >= ? ORDER BY id DESC LIMIT 1 OFFSET ?)`,
			[]any{int(slog.LevelError), int(slog.LevelError), b.maxRows}},
	}
	for _, s := range stmts {
		if _, err := b.db.ExecContext(ctx, s.query, s.args...); err != nil {
			if ctx.Err() == nil {
				b.logger.Warn("logbook: prune failed", "err", err)
			}
			return
		}
	}
}

// requestPrune asks Run to prune soon, without waiting for it.
func (b *Book) requestPrune() {
	select {
	case b.prune <- struct{}{}:
	default:
	}
}

// Clear deletes every stored record. Records still queued are written
// afterwards, so a record logged during the clear may survive it.
func (b *Book) Clear(ctx context.Context) error {
	_, err := b.db.ExecContext(ctx, `DELETE FROM logs`)
	return err
}

// Defaults returns the retention used when none has been saved.
func (b *Book) Defaults() Retention {
	return b.defaults
}

type storedRetention struct {
	Regular string `json:"regular"`
	Errors  string `json:"errors"`
}

// Retention returns the saved retention, or the defaults.
func (b *Book) Retention(ctx context.Context) (Retention, error) {
	var raw string
	err := b.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, retentionKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return b.defaults, nil
	}
	if err != nil {
		return b.defaults, err
	}
	var st storedRetention
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return b.defaults, nil //nolint:nilerr // an unreadable setting falls back to the defaults
	}
	r := b.defaults
	if d, err := time.ParseDuration(st.Regular); err == nil {
		r.Regular = d
	}
	if d, err := time.ParseDuration(st.Errors); err == nil {
		r.Errors = d
	}
	return r, nil
}

// SetRetention validates and saves r, then prunes with it.
func (b *Book) SetRetention(ctx context.Context, r Retention) (Retention, error) {
	if err := r.Validate(); err != nil {
		return Retention{}, err
	}
	raw, err := json.Marshal(storedRetention{Regular: r.Regular.String(), Errors: r.Errors.String()})
	if err != nil {
		return Retention{}, err
	}
	_, err = b.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, retentionKey, string(raw))
	if err != nil {
		return Retention{}, err
	}
	b.requestPrune()
	return r, nil
}

// ResetRetention forgets the saved retention, returning to the defaults.
func (b *Book) ResetRetention(ctx context.Context) (Retention, error) {
	if _, err := b.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, retentionKey); err != nil {
		return Retention{}, err
	}
	b.requestPrune()
	return b.defaults, nil
}
