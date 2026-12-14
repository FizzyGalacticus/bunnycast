package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// effHeight prefers the resolution found by probing over the declared one.
	effHeight = "(CASE WHEN c.probe_height > 0 THEN c.probe_height ELSE c.height END)"
	bucketSQL = "(CASE WHEN " + effHeight + " >= 2160 THEN '4K' WHEN " + effHeight + " >= 1080 THEN '1080p' WHEN " +
		effHeight + " >= 720 THEN '720p' WHEN " + effHeight + " > 0 THEN 'SD' ELSE 'Unknown' END)"

	channelCols = `c.id, c.source_id, s.name, s.provider, c.name, c.tvg_id, c.logo, c.url, c.referrer,
	c.user_agent, c.group_title, c.categories, c.country, c.country_text, c.languages, c.language_names,
	c.quality, c.height, c.probe_height, c.nsfw, c.network, c.website, c.labels, c.guide_refs,
	c.status, c.checked_at, c.latency_ms, c.codecs`
	channelFrom = ` FROM channels c JOIN sources s ON s.id = c.source_id`

	// LanguageNone and CategoryNone are facet values for channels with no
	// language or category.
	LanguageNone = "none"
	CategoryNone = "none"
)

// ReplaceSource stores the channels just fetched from a source, removing
// any it no longer lists. Probe results for channels that remain are kept.
func (s *Store) ReplaceSource(ctx context.Context, src Source, chans []Channel) error {
	gen := time.Now().UnixNano()
	tx, err := s.rw.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, upsertChannelSQL)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	sourceText := strings.TrimSpace(src.Name + " " + src.Provider)
	for _, c := range chans {
		if _, err := stmt.ExecContext(ctx,
			c.ID, src.ID, gen, c.Name, c.TvgID, c.Logo, c.URL, c.Referrer, c.UserAgent, c.Group,
			joinList(c.Categories), c.Country, strings.TrimSpace(c.Country+" "+c.CountryName),
			joinList(c.Languages), joinList(c.LanguageNames),
			strings.TrimSpace(strings.Join(c.Languages, " ")+" "+strings.Join(c.LanguageNames, " ")),
			c.Quality, c.Height, qualityText(c.Quality, c.Height), boolInt(c.NSFW), c.Network, c.Website,
			strings.Join(c.Labels, ";"), encodeGuideRefs(c.GuideRefs), sourceText,
		); err != nil {
			return fmt.Errorf("catalog: store channel %s: %w", c.ID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM channels WHERE source_id = ? AND gen <> ?`, src.ID, gen); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE sources SET last_refresh = ?, last_error = '', channel_count = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), len(chans), src.ID,
	); err != nil {
		return err
	}
	if err := refreshSnapshots(ctx, tx, src.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.gen.Add(1)
	return nil
}

const upsertChannelSQL = `
INSERT INTO channels (id, source_id, gen, name, tvg_id, logo, url, referrer, user_agent, group_title,
	categories, country, country_text, languages, language_names, language_text,
	quality, height, quality_text, nsfw, network, website, labels, guide_refs, source_text)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	source_id = excluded.source_id, gen = excluded.gen, name = excluded.name, tvg_id = excluded.tvg_id,
	logo = excluded.logo, url = excluded.url, referrer = excluded.referrer, user_agent = excluded.user_agent,
	group_title = excluded.group_title, categories = excluded.categories, country = excluded.country,
	country_text = excluded.country_text, languages = excluded.languages,
	language_names = excluded.language_names, language_text = excluded.language_text,
	quality = CASE WHEN channels.probe_height > 0 THEN channels.quality ELSE excluded.quality END,
	height = excluded.height,
	quality_text = CASE WHEN channels.probe_height > 0 THEN channels.quality_text ELSE excluded.quality_text END,
	nsfw = excluded.nsfw, network = excluded.network, website = excluded.website, labels = excluded.labels,
	guide_refs = excluded.guide_refs, source_text = excluded.source_text`

// refreshSnapshots updates the saved copy of each lineup channel from the
// source, so a channel that later disappears keeps its latest details.
func refreshSnapshots(ctx context.Context, tx *sql.Tx, sourceID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+channelCols+channelFrom+
		` JOIN lineup l ON l.channel_id = c.id WHERE c.source_id = ?`, sourceID)
	if err != nil {
		return err
	}
	chans, err := scanChannels(rows)
	if err != nil {
		return err
	}
	for _, c := range chans {
		if _, err := tx.ExecContext(ctx, `UPDATE lineup SET snapshot = ? WHERE channel_id = ?`, encodeJSON(c), c.ID); err != nil {
			return err
		}
	}
	return nil
}

// SetProbe records the result of checking a channel's stream. A detected
// resolution replaces the declared quality.
func (s *Store) SetProbe(ctx context.Context, id string, r ProbeResult) error {
	checked := r.CheckedAt.UTC().Format(time.RFC3339)
	var err error
	if r.Height > 0 {
		quality := strconv.Itoa(r.Height) + "p"
		_, err = s.rw.ExecContext(ctx, `UPDATE channels SET status = ?, checked_at = ?, latency_ms = ?, codecs = ?,
			probe_height = ?, quality = ?, quality_text = ? WHERE id = ?`,
			r.Status, checked, r.LatencyMS, r.Codecs, r.Height, quality, qualityText(quality, r.Height), id)
	} else {
		_, err = s.rw.ExecContext(ctx, `UPDATE channels SET status = ?, checked_at = ?, latency_ms = ?,
			codecs = CASE WHEN ? <> '' THEN ? ELSE codecs END WHERE id = ?`,
			r.Status, checked, r.LatencyMS, r.Codecs, r.Codecs, id)
	}
	if err == nil {
		s.gen.Add(1)
	}
	return err
}

// Channels returns the channels with the given IDs, keyed by ID. Unknown IDs
// are absent from the result.
func (s *Store) Channels(ctx context.Context, ids []string) (map[string]Channel, error) {
	out := make(map[string]Channel, len(ids))
	// Stay well under SQLite's bound-parameter limit.
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		rows, err := s.ro.QueryContext(ctx, `SELECT `+channelCols+channelFrom+
			` WHERE c.id IN (`+placeholders(len(chunk))+`)`, anySlice(chunk)...)
		if err != nil {
			return nil, err
		}
		chans, err := scanChannels(rows)
		if err != nil {
			return nil, err
		}
		for _, c := range chans {
			out[c.ID] = c
		}
	}
	return out, nil
}

// Query describes a channel search. Empty filters match everything.
type Query struct {
	// Text is matched against names, IDs, groups, categories, countries,
	// languages, quality, sources and networks. Every word must match,
	// as a prefix.
	Text       string
	Sources    []string
	Providers  []string
	Countries  []string
	Languages  []string
	Qualities  []string
	Categories []string
	Statuses   []string
	// IncludeNSFW shows channels flagged as adult content.
	IncludeNSFW bool
	// AdultOnly shows only channels flagged as adult content.
	AdultOnly bool
	// InLineup filters on lineup membership: "yes", "no" or "" for both.
	InLineup string
	// Sort is one of name, country, language, quality, source, group,
	// status or relevance. Relevance needs Text and is the default with it.
	Sort   string
	Desc   bool
	Limit  int
	Offset int
}

// Result is one search hit.
type Result struct {
	Channel
	InLineup bool `json:"inLineup"`
}

// Page is one page of search results.
type Page struct {
	Total int      `json:"total"`
	Items []Result `json:"items"`
}

var sortColumns = map[string]string{
	"name":     "c.name COLLATE NOCASE",
	"country":  "c.country_text COLLATE NOCASE",
	"language": "c.language_names COLLATE NOCASE",
	"quality":  effHeight,
	"source":   "s.name COLLATE NOCASE",
	"group":    "c.group_title COLLATE NOCASE",
	"status":   "c.status",
}

// Search returns one page of channels matching q.
func (s *Store) Search(ctx context.Context, q Query) (Page, error) {
	var where []string
	var args []any
	from := channelFrom + ` LEFT JOIN lineup l ON l.channel_id = c.id`

	text, adultTerm := splitAdultTerms(q.Text)
	match := ftsQuery(text)
	if match != "" {
		from += ` JOIN channels_fts f ON f.rowid = c.rowid`
		where = append(where, "channels_fts MATCH ?")
		args = append(args, match)
	}
	where = append(where, "s.enabled = 1")
	switch {
	case q.AdultOnly || adultTerm:
		where = append(where, adultSQL)
	case !q.IncludeNSFW:
		where = append(where, "NOT "+adultSQL)
	}
	where, args = inFilter(where, args, "c.source_id", q.Sources)
	where, args = inFilter(where, args, "s.provider", q.Providers)
	where, args = inFilter(where, args, "c.country", q.Countries)
	where, args = inFilter(where, args, bucketSQL, q.Qualities)
	where, args = listFilter(where, args, "c.languages", q.Languages, LanguageNone)
	where, args = listFilter(where, args, "c.categories", q.Categories, CategoryNone)
	where, args = statusFilter(where, args, q.Statuses)
	switch q.InLineup {
	case "yes":
		where = append(where, "l.channel_id IS NOT NULL")
	case "no":
		where = append(where, "l.channel_id IS NULL")
	}
	whereSQL := " WHERE " + strings.Join(where, " AND ")

	var page Page
	if err := s.ro.QueryRowContext(ctx, "SELECT COUNT(*)"+from+whereSQL, args...).Scan(&page.Total); err != nil {
		return Page{}, fmt.Errorf("catalog: search: %w", err)
	}

	order := sortColumns[q.Sort]
	if order == "" || q.Sort == "relevance" {
		order = sortColumns["name"]
		if match != "" {
			order = "f.rank"
		}
	}
	dir := " ASC"
	if q.Desc {
		dir = " DESC"
	}
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	sqlText := "SELECT " + channelCols + ", l.channel_id IS NOT NULL" + from + whereSQL +
		" ORDER BY " + order + dir + ", c.name COLLATE NOCASE, c.id LIMIT ? OFFSET ?"
	rows, err := s.ro.QueryContext(ctx, sqlText, append(args, limit, max(q.Offset, 0))...)
	if err != nil {
		return Page{}, fmt.Errorf("catalog: search: %w", err)
	}
	defer func() { _ = rows.Close() }()
	page.Items = []Result{}
	for rows.Next() {
		var r Result
		c, err := scanChannel(rows, &r.InLineup)
		if err != nil {
			return Page{}, err
		}
		r.Channel = c
		page.Items = append(page.Items, r)
	}
	return page, rows.Err()
}

// ftsQuery turns free text into an FTS5 query where every word must match
// as a prefix. Quoting each word neutralizes FTS5 operators.
// adultSQL matches channels flagged as adult content or in the adult
// category.
const adultSQL = "(c.nsfw = 1 OR ',' || c.categories || ',' LIKE '%,xxx,%')"

// adultTerms are search words that select adult channels rather than
// matching text.
var adultTerms = map[string]bool{"adult": true, "nsfw": true, "xxx": true}

// splitAdultTerms removes adult terms from a search, reporting whether
// there were any.
func splitAdultTerms(text string) (string, bool) {
	var kept []string
	found := false
	for word := range strings.FieldsSeq(text) {
		if adultTerms[strings.ToLower(word)] {
			found = true
			continue
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, " "), found
}

func ftsQuery(text string) string {
	var terms []string
	for word := range strings.FieldsSeq(text) {
		word = strings.ReplaceAll(word, `"`, "")
		if word == "" {
			continue
		}
		terms = append(terms, `"`+word+`"*`)
	}
	return strings.Join(terms, " ")
}

func inFilter(where []string, args []any, col string, values []string) ([]string, []any) {
	if len(values) == 0 {
		return where, args
	}
	where = append(where, col+" IN ("+placeholders(len(values))+")")
	return where, append(args, anySlice(values)...)
}

// listFilter matches a comma-separated list column containing any value.
func listFilter(where []string, args []any, col string, values []string, none string) ([]string, []any) {
	if len(values) == 0 {
		return where, args
	}
	var ors []string
	for _, v := range values {
		if v == none {
			ors = append(ors, col+" = ''")
			continue
		}
		ors = append(ors, "(',' || "+col+" || ',') LIKE ?")
		args = append(args, "%,"+v+",%")
	}
	return append(where, "("+strings.Join(ors, " OR ")+")"), args
}

func statusFilter(where []string, args []any, values []string) ([]string, []any) {
	if len(values) == 0 {
		return where, args
	}
	mapped := make([]string, len(values))
	for i, v := range values {
		if v == StatusUnknown {
			v = ""
		}
		mapped[i] = v
	}
	return inFilter(where, args, "c.status", mapped)
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func anySlice(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// rowScanner is satisfied by *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanChannel reads the channelCols columns, then any extra destinations.
func scanChannel(sc rowScanner, extra ...any) (Channel, error) {
	var c Channel
	var categories, countryText, languages, languageNames, labels, guideRefs, checkedAt string
	var probeHeight int
	dest := []any{&c.ID, &c.SourceID, &c.SourceName, &c.Provider, &c.Name, &c.TvgID, &c.Logo, &c.URL,
		&c.Referrer, &c.UserAgent, &c.Group, &categories, &c.Country, &countryText,
		&languages, &languageNames, &c.Quality, &c.Height, &probeHeight, &c.NSFW,
		&c.Network, &c.Website, &labels, &guideRefs, &c.Status, &checkedAt,
		&c.LatencyMS, &c.Codecs}
	if err := sc.Scan(append(dest, extra...)...); err != nil {
		return Channel{}, err
	}
	c.Categories = splitList(categories)
	c.CountryName = strings.TrimSpace(strings.TrimPrefix(countryText, c.Country))
	c.Languages = splitList(languages)
	c.LanguageNames = splitList(languageNames)
	if labels != "" {
		c.Labels = strings.Split(labels, ";")
	}
	c.GuideRefs = decodeGuideRefs(guideRefs)
	if probeHeight > 0 {
		c.Height = probeHeight
	}
	if t, err := time.Parse(time.RFC3339, checkedAt); err == nil {
		c.CheckedAt = &t
	}
	return c, nil
}

func scanChannels(rows *sql.Rows) ([]Channel, error) {
	defer func() { _ = rows.Close() }()
	var out []Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func encodeGuideRefs(refs []GuideRef) string {
	if len(refs) == 0 {
		return ""
	}
	return encodeJSON(refs)
}

func decodeGuideRefs(s string) []GuideRef {
	if s == "" {
		return nil
	}
	var refs []GuideRef
	if json.Unmarshal([]byte(s), &refs) != nil {
		return nil
	}
	return refs
}
