package logbook

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
)

const (
	defaultLimit = 200
	maxLimit     = 1000
)

// Query selects records, newest first.
type Query struct {
	// MinLevel keeps records at or above this level.
	MinLevel slog.Level
	// Text keeps records whose message or attributes contain it, ignoring
	// case.
	Text string
	// Before keeps records older than this ID, for paging; 0 starts at the
	// newest.
	Before int64
	Limit  int
}

// Page is a page of records and how many are stored in all.
type Page struct {
	Entries []Entry `json:"entries"`
	More    bool    `json:"more"`
	Counts  Counts  `json:"counts"`
}

// Counts are how many records are stored, by kind.
type Counts struct {
	Regular int `json:"regular"`
	Errors  int `json:"errors"`
}

// Query returns records matching q, newest first.
func (b *Book) Query(ctx context.Context, q Query) (Page, error) {
	limit := q.Limit
	if limit <= 0 || limit > maxLimit {
		limit = defaultLimit
	}
	where := []string{"level >= ?"}
	args := []any{int(q.MinLevel)}
	if q.Before > 0 {
		where = append(where, "id < ?")
		args = append(args, q.Before)
	}
	if text := strings.TrimSpace(q.Text); text != "" {
		where = append(where, "instr(lower(msg || ' ' || attrs), lower(?)) > 0")
		args = append(args, text)
	}
	args = append(args, limit+1)

	rows, err := b.db.QueryContext(ctx, `SELECT id, ts, level, msg, attrs FROM logs WHERE `+
		strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return Page{}, err
	}
	defer func() { _ = rows.Close() }()

	page := Page{Entries: []Entry{}}
	for rows.Next() {
		var (
			e     Entry
			ts    int64
			level int
			attrs string
		)
		if err := rows.Scan(&e.ID, &ts, &level, &e.Message, &attrs); err != nil {
			return Page{}, err
		}
		e.Time = time.UnixMilli(ts).UTC()
		e.Level = slog.Level(level)
		if attrs != "" {
			_ = json.Unmarshal([]byte(attrs), &e.Attrs)
		}
		page.Entries = append(page.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if len(page.Entries) > limit {
		page.Entries, page.More = page.Entries[:limit], true
	}

	err = b.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM logs WHERE level < ?),
		(SELECT count(*) FROM logs WHERE level >= ?)`,
		int(slog.LevelError), int(slog.LevelError)).Scan(&page.Counts.Regular, &page.Counts.Errors)
	return page, err
}
