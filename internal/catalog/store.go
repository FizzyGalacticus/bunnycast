package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	// Pure-Go SQLite driver, so the binary stays static and CGO-free.
	_ "modernc.org/sqlite"
)

// Store is the SQLite-backed catalog. Writes go through a single connection;
// reads use a separate pool so searches never wait on a refresh.
type Store struct {
	rw *sql.DB
	ro *sql.DB

	// gen increments on every channel change, invalidating cached facets.
	gen       atomic.Uint64
	facetM    sync.Mutex
	facets    *Facets
	facetsAll *Facets
	facetG    uint64
}

// Open opens (creating if needed) the database at path and migrates it.
func Open(ctx context.Context, path string) (*Store, error) {
	rw, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, err
	}
	rw.SetMaxOpenConns(1)

	s := &Store{rw: rw}
	if err := s.migrate(ctx); err != nil {
		_ = rw.Close()
		return nil, fmt.Errorf("catalog: migrate: %w", err)
	}

	ro, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		_ = rw.Close()
		return nil, err
	}
	ro.SetMaxOpenConns(4)
	s.ro = ro
	return s, nil
}

func dsn(path string, readOnly bool) string {
	q := url.Values{}
	// temp_store(MEMORY): a scratch container has no /tmp for SQLite's
	// temporary files.
	for _, p := range []string{"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(ON)", "temp_store(MEMORY)"} {
		q.Add("_pragma", p)
	}
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	}
	return "file:" + path + "?" + q.Encode()
}

// Close closes the database.
func (s *Store) Close() error {
	return errors.Join(s.ro.Close(), s.rw.Close())
}

// migrations run in order; the database's user_version records how many
// have been applied. Never edit an applied migration: append a new one.
var migrations = []string{
	`
CREATE TABLE sources (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL,
	provider      TEXT NOT NULL DEFAULT '',
	kind          TEXT NOT NULL,
	url           TEXT NOT NULL,
	guide_url     TEXT NOT NULL DEFAULT '',
	country       TEXT NOT NULL DEFAULT '',
	language      TEXT NOT NULL DEFAULT '',
	builtin       INTEGER NOT NULL DEFAULT 0,
	enabled       INTEGER NOT NULL DEFAULT 1,
	position      INTEGER NOT NULL DEFAULT 0,
	last_refresh  TEXT NOT NULL DEFAULT '',
	last_error    TEXT NOT NULL DEFAULT '',
	channel_count INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE channels (
	id             TEXT PRIMARY KEY,
	source_id      TEXT NOT NULL REFERENCES sources(id) ON DELETE CASCADE,
	gen            INTEGER NOT NULL,
	name           TEXT NOT NULL,
	tvg_id         TEXT NOT NULL DEFAULT '',
	logo           TEXT NOT NULL DEFAULT '',
	url            TEXT NOT NULL,
	referrer       TEXT NOT NULL DEFAULT '',
	user_agent     TEXT NOT NULL DEFAULT '',
	group_title    TEXT NOT NULL DEFAULT '',
	categories     TEXT NOT NULL DEFAULT '',
	country        TEXT NOT NULL DEFAULT '',
	country_text   TEXT NOT NULL DEFAULT '',
	languages      TEXT NOT NULL DEFAULT '',
	language_names TEXT NOT NULL DEFAULT '',
	language_text  TEXT NOT NULL DEFAULT '',
	quality        TEXT NOT NULL DEFAULT '',
	height         INTEGER NOT NULL DEFAULT 0,
	quality_text   TEXT NOT NULL DEFAULT '',
	nsfw           INTEGER NOT NULL DEFAULT 0,
	network        TEXT NOT NULL DEFAULT '',
	website        TEXT NOT NULL DEFAULT '',
	labels         TEXT NOT NULL DEFAULT '',
	guide_refs     TEXT NOT NULL DEFAULT '',
	source_text    TEXT NOT NULL DEFAULT '',
	status         TEXT NOT NULL DEFAULT '',
	checked_at     TEXT NOT NULL DEFAULT '',
	latency_ms     INTEGER NOT NULL DEFAULT 0,
	codecs         TEXT NOT NULL DEFAULT '',
	probe_height   INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX channels_source ON channels(source_id, gen);
CREATE INDEX channels_name ON channels(name COLLATE NOCASE);
CREATE INDEX channels_country ON channels(country);

CREATE VIRTUAL TABLE channels_fts USING fts5(
	name, tvg_id, group_title, categories, country_text, language_text,
	quality_text, source_text, network,
	content='channels', content_rowid='rowid',
	tokenize='unicode61 remove_diacritics 2'
);
CREATE TRIGGER channels_ai AFTER INSERT ON channels BEGIN
	INSERT INTO channels_fts(rowid, name, tvg_id, group_title, categories, country_text, language_text, quality_text, source_text, network)
	VALUES (new.rowid, new.name, new.tvg_id, new.group_title, new.categories, new.country_text, new.language_text, new.quality_text, new.source_text, new.network);
END;
CREATE TRIGGER channels_ad AFTER DELETE ON channels BEGIN
	INSERT INTO channels_fts(channels_fts, rowid, name, tvg_id, group_title, categories, country_text, language_text, quality_text, source_text, network)
	VALUES ('delete', old.rowid, old.name, old.tvg_id, old.group_title, old.categories, old.country_text, old.language_text, old.quality_text, old.source_text, old.network);
END;
CREATE TRIGGER channels_au AFTER UPDATE OF name, tvg_id, group_title, categories, country_text, language_text, quality_text, source_text, network ON channels BEGIN
	INSERT INTO channels_fts(channels_fts, rowid, name, tvg_id, group_title, categories, country_text, language_text, quality_text, source_text, network)
	VALUES ('delete', old.rowid, old.name, old.tvg_id, old.group_title, old.categories, old.country_text, old.language_text, old.quality_text, old.source_text, old.network);
	INSERT INTO channels_fts(rowid, name, tvg_id, group_title, categories, country_text, language_text, quality_text, source_text, network)
	VALUES (new.rowid, new.name, new.tvg_id, new.group_title, new.categories, new.country_text, new.language_text, new.quality_text, new.source_text, new.network);
END;

CREATE TABLE lineup (
	channel_id       TEXT PRIMARY KEY,
	position         INTEGER NOT NULL,
	number           INTEGER NOT NULL DEFAULT 0,
	name             TEXT NOT NULL DEFAULT '',
	group_title      TEXT NOT NULL DEFAULT '',
	logo             TEXT NOT NULL DEFAULT '',
	guide_url        TEXT NOT NULL DEFAULT '',
	guide_channel_id TEXT NOT NULL DEFAULT '',
	snapshot         TEXT NOT NULL,
	added_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

CREATE TABLE settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`,
	// 2: per-channel transcoding choice ('', 'always' or 'never').
	`ALTER TABLE lineup ADD COLUMN transcode TEXT NOT NULL DEFAULT '';`,
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.rw.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.rw.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func joinList(xs []string) string {
	return strings.Join(xs, ",")
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func encodeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
