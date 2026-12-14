package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// Override holds the user's changes to a lineup channel. Empty fields keep
// the source's value; a zero Number means "next after the previous one".
type Override struct {
	Number         int    `json:"number,omitempty"`
	Name           string `json:"name,omitempty"`
	Group          string `json:"group,omitempty"`
	Logo           string `json:"logo,omitempty"`
	GuideURL       string `json:"guideUrl,omitempty"`
	GuideChannelID string `json:"guideChannelId,omitempty"`
	// Transcode overrides the playlist's stream mode for this channel:
	// TranscodeDefault, TranscodeAlways or TranscodeNever.
	Transcode string `json:"transcode,omitempty"`
}

// Per-channel transcoding choices.
const (
	// TranscodeDefault follows the playlist's stream mode.
	TranscodeDefault = ""
	// TranscodeAlways sends the channel through the transcoder.
	TranscodeAlways = "always"
	// TranscodeNever never transcodes the channel.
	TranscodeNever = "never"
)

// LineupEntry is a channel the user picked for the generated playlist.
type LineupEntry struct {
	Channel Channel `json:"channel"`
	// Missing is set when the source no longer lists the channel; the
	// last known details are used.
	Missing  bool     `json:"missing"`
	Position int      `json:"position"`
	Number   int      `json:"number"`
	Override Override `json:"override"`
}

// Name returns the name to publish.
func (e LineupEntry) Name() string {
	return orValue(e.Override.Name, e.Channel.Name)
}

// Group returns the group to publish: the override, the playlist group or
// the first category.
func (e LineupEntry) Group() string {
	if e.Override.Group != "" {
		return e.Override.Group
	}
	if e.Channel.Group != "" {
		return e.Channel.Group
	}
	if len(e.Channel.Categories) > 0 {
		return e.Channel.Categories[0]
	}
	return ""
}

// Logo returns the logo to publish.
func (e LineupEntry) Logo() string {
	return orValue(e.Override.Logo, e.Channel.Logo)
}

// GuideRefs returns the guide channels to try, in order: the user's choice
// first, then the ones found automatically.
func (e LineupEntry) GuideRefs() []GuideRef {
	refs := e.Channel.GuideRefs
	if e.Override.GuideURL != "" && e.Override.GuideChannelID != "" {
		refs = append([]GuideRef{{URL: e.Override.GuideURL, ChannelID: e.Override.GuideChannelID}}, refs...)
	}
	return refs
}

// Lineup returns the lineup in order, numbering channels from start.
func (s *Store) Lineup(ctx context.Context, start int) ([]LineupEntry, error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT l.channel_id, l.position, l.number, l.name, l.group_title,
		l.logo, l.guide_url, l.guide_channel_id, l.transcode, l.snapshot FROM lineup l ORDER BY l.position, l.added_at`)
	if err != nil {
		return nil, err
	}
	var entries []LineupEntry
	var snapshots []string
	for rows.Next() {
		var e LineupEntry
		var id, snapshot string
		o := &e.Override
		if err := rows.Scan(&id, &e.Position, &o.Number, &o.Name, &o.Group, &o.Logo,
			&o.GuideURL, &o.GuideChannelID, &o.Transcode, &snapshot); err != nil {
			_ = rows.Close()
			return nil, err
		}
		e.Channel.ID = id
		entries = append(entries, e)
		snapshots = append(snapshots, snapshot)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.Channel.ID
	}
	live, err := s.Channels(ctx, ids)
	if err != nil {
		return nil, err
	}

	next := max(start, 1)
	for i := range entries {
		e := &entries[i]
		if c, ok := live[e.Channel.ID]; ok {
			e.Channel = c
		} else {
			e.Missing = true
			_ = json.Unmarshal([]byte(snapshots[i]), &e.Channel)
		}
		e.Number = next
		if e.Override.Number > 0 {
			e.Number = e.Override.Number
		}
		next = e.Number + 1
	}
	return entries, nil
}

// AddToLineup appends channels to the end of the lineup, skipping any
// already in it. It returns how many were added.
func (s *Store) AddToLineup(ctx context.Context, ids []string) (int, error) {
	chans, err := s.Channels(ctx, ids)
	if err != nil {
		return 0, err
	}
	tx, err := s.rw.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var pos int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM lineup`).Scan(&pos); err != nil {
		return 0, err
	}
	added := 0
	for _, id := range ids {
		c, ok := chans[id]
		if !ok {
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO lineup (channel_id, position, snapshot) VALUES (?, ?, ?)
			ON CONFLICT(channel_id) DO NOTHING`, id, pos, encodeJSON(c))
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
			pos++
		}
	}
	return added, tx.Commit()
}

// RemoveFromLineup drops channels from the lineup.
func (s *Store) RemoveFromLineup(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.rw.ExecContext(ctx, `DELETE FROM lineup WHERE channel_id IN (`+placeholders(len(ids))+`)`, anySlice(ids)...)
	return err
}

// ReorderLineup puts the given channels first, in order; the rest follow in
// their current order.
func (s *Store) ReorderLineup(ctx context.Context, ids []string) error {
	tx, err := s.rw.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	current, err := lineupIDs(ctx, tx)
	if err != nil {
		return err
	}
	inLineup := map[string]bool{}
	for _, id := range current {
		inLineup[id] = true
	}
	var order []string
	placed := map[string]bool{}
	for _, id := range append(ids, current...) {
		if inLineup[id] && !placed[id] {
			placed[id] = true
			order = append(order, id)
		}
	}
	for i, id := range order {
		if _, err := tx.ExecContext(ctx, `UPDATE lineup SET position = ? WHERE channel_id = ?`, i, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateLineupEntry replaces the user's overrides for one channel.
func (s *Store) UpdateLineupEntry(ctx context.Context, id string, o Override) error {
	if o.Number < 0 {
		return fmt.Errorf("catalog: channel number must not be negative")
	}
	switch o.Transcode {
	case TranscodeDefault, TranscodeAlways, TranscodeNever:
	default:
		return fmt.Errorf("catalog: transcode must be empty, %q or %q", TranscodeAlways, TranscodeNever)
	}
	res, err := s.rw.ExecContext(ctx, `UPDATE lineup SET number = ?, name = ?, group_title = ?, logo = ?,
		guide_url = ?, guide_channel_id = ?, transcode = ? WHERE channel_id = ?`,
		o.Number, o.Name, o.Group, o.Logo, o.GuideURL, o.GuideChannelID, o.Transcode, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func lineupIDs(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT channel_id FROM lineup ORDER BY position, added_at`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
