package catalog

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrNotFound is returned when the named record does not exist.
var ErrNotFound = errors.New("not found")

// ErrBuiltin is returned when trying to delete a built-in source.
var ErrBuiltin = errors.New("built-in sources can be disabled but not deleted")

// SyncBuiltins records the built-in sources, keeping each one's enabled
// flag and refresh status, and removes built-ins no longer offered.
func (s *Store) SyncBuiltins(ctx context.Context, defs []Source) error {
	tx, err := s.rw.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	keep := make([]string, 0, len(defs))
	for i, d := range defs {
		keep = append(keep, d.ID)
		if _, err := tx.ExecContext(ctx, `INSERT INTO sources (id, name, provider, kind, url, guide_url, country,
			language, builtin, enabled, position) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
			ON CONFLICT(id) DO UPDATE SET name = excluded.name, provider = excluded.provider, kind = excluded.kind,
			url = excluded.url, guide_url = excluded.guide_url, country = excluded.country,
			language = excluded.language, builtin = 1, position = excluded.position`,
			d.ID, d.Name, d.Provider, d.Kind, d.URL, d.GuideURL, d.Country, d.Language, boolInt(d.Enabled), i,
		); err != nil {
			return err
		}
	}
	query := `DELETE FROM sources WHERE builtin = 1`
	if len(keep) > 0 {
		query += ` AND id NOT IN (` + placeholders(len(keep)) + `)`
	}
	if _, err := tx.ExecContext(ctx, query, anySlice(keep)...); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.gen.Add(1)
	return nil
}

// Sources lists every source: built-ins in their defined order, then the
// user's own.
func (s *Store) Sources(ctx context.Context) ([]Source, error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT id, name, provider, kind, url, guide_url, country, language,
		builtin, enabled, last_refresh, last_error, channel_count FROM sources
		ORDER BY builtin DESC, position, name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Source
	for rows.Next() {
		var src Source
		var last string
		if err := rows.Scan(&src.ID, &src.Name, &src.Provider, &src.Kind, &src.URL, &src.GuideURL, &src.Country,
			&src.Language, &src.Builtin, &src.Enabled, &last, &src.LastError, &src.Channels); err != nil {
			return nil, err
		}
		src.LastRefresh, _ = time.Parse(time.RFC3339, last)
		out = append(out, src)
	}
	return out, rows.Err()
}

// Source returns one source.
func (s *Store) Source(ctx context.Context, id string) (Source, error) {
	all, err := s.Sources(ctx)
	if err != nil {
		return Source{}, err
	}
	for _, src := range all {
		if src.ID == id {
			return src, nil
		}
	}
	return Source{}, ErrNotFound
}

// AddSource stores a user-defined source.
func (s *Store) AddSource(ctx context.Context, src Source) error {
	_, err := s.rw.ExecContext(ctx, `INSERT INTO sources (id, name, provider, kind, url, guide_url, country,
		language, builtin, enabled, position) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, 0)`,
		src.ID, src.Name, src.Provider, src.Kind, src.URL, src.GuideURL, src.Country, src.Language, boolInt(src.Enabled))
	return err
}

// SetSourceEnabled turns a source on or off. Channels of disabled sources
// are hidden from searches but stay in the lineup.
func (s *Store) SetSourceEnabled(ctx context.Context, id string, enabled bool) error {
	res, err := s.rw.ExecContext(ctx, `UPDATE sources SET enabled = ? WHERE id = ?`, boolInt(enabled), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.gen.Add(1)
	return nil
}

// DeleteSource removes a user-defined source and its channels.
func (s *Store) DeleteSource(ctx context.Context, id string) error {
	var builtin bool
	err := s.rw.QueryRowContext(ctx, `SELECT builtin FROM sources WHERE id = ?`, id).Scan(&builtin)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case builtin:
		return ErrBuiltin
	}
	if _, err := s.rw.ExecContext(ctx, `DELETE FROM sources WHERE id = ?`, id); err != nil {
		return err
	}
	s.gen.Add(1)
	return nil
}

// RecordSourceError notes a failed refresh without touching the channels
// from the last good one.
func (s *Store) RecordSourceError(ctx context.Context, id string, msg string) error {
	_, err := s.rw.ExecContext(ctx, `UPDATE sources SET last_error = ? WHERE id = ?`, msg, id)
	return err
}

// Setting returns a stored setting, or fallback when unset.
func (s *Store) Setting(ctx context.Context, key, fallback string) (string, error) {
	var v string
	err := s.ro.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	}
	return v, err
}

// SetSetting stores a setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.rw.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
