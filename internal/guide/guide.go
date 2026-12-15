// Package guide builds the XMLTV guide for the lineup. Each lineup channel
// names the guide channels that may describe it; the builder downloads only
// the guides it needs, keeps only the wanted programmes, and renames their
// channels to the lineup's IDs.
package guide

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
	"github.com/FizzyGalacticus/bunnycast/internal/xmltv"
)

// Target is a lineup channel that wants a guide.
type Target struct {
	OutID  string
	Name   string
	Logo   string
	Number int
	// Country is the channel's ISO country code, used to pick fallback
	// guides and to recognize US call signs.
	Country string
	// Refs are the guide channels to try, best first.
	Refs []catalog.GuideRef
}

// Match records where a channel's programmes came from.
type Match struct {
	URL        string `json:"url"`
	ChannelID  string `json:"channelId"`
	ByName     bool   `json:"byName,omitempty"`
	Programmes int    `json:"programmes"`
}

// Result summarizes a build.
type Result struct {
	BuiltAt    time.Time        `json:"builtAt"`
	Duration   string           `json:"duration"`
	Channels   int              `json:"channels"`
	Matched    int              `json:"matched"`
	Programmes int              `json:"programmes"`
	Matches    map[string]Match `json:"matches"`
	// Errors maps guide URLs that could not be read to the reason.
	Errors map[string]string `json:"errors,omitempty"`
}

// Option configures a Builder.
type Option func(*Builder)

// WithMaxAge sets how long downloaded guides are reused.
func WithMaxAge(d time.Duration) Option {
	return func(b *Builder) { b.maxAge = d }
}

// WithPast sets how far back programmes are kept.
func WithPast(d time.Duration) Option {
	return func(b *Builder) { b.past = d }
}

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option {
	return func(b *Builder) { b.logger = l }
}

// WithGenerator sets the generator name written into the guide.
func WithGenerator(name string) Option {
	return func(b *Builder) { b.generator = name }
}

// WithFallback searches the guides f names, by channel name, for lineup
// channels that no reference or extra guide matched.
func WithFallback(f Fallback) Option {
	return func(b *Builder) { b.fallback = f }
}

// Builder produces guide files.
type Builder struct {
	getter    fetch.Getter
	maxAge    time.Duration
	past      time.Duration
	generator string
	fallback  Fallback
	logger    *slog.Logger
	now       func() time.Time
}

// NewBuilder returns a Builder that downloads guides through getter.
func NewBuilder(getter fetch.Getter, opts ...Option) *Builder {
	b := &Builder{
		getter:    getter,
		maxAge:    6 * time.Hour,
		past:      6 * time.Hour,
		generator: "bunnycast",
		logger:    slog.New(slog.DiscardHandler),
		now:       time.Now,
	}
	for _, opt := range opts {
		opt(b)
	}
	return b
}

// build is the state of one Build call.
type build struct {
	*Builder
	targets []Target
	body    io.Writer
	matches map[string]Match
	errors  map[string]string
	// ids and names record, per guide URL already read, the channel IDs and
	// normalized display names it contains.
	ids   map[string]map[string]bool
	names map[string]map[string][]string
}

// Build writes a gzip-compressed XMLTV guide for targets to dest. Guides in
// extra are also searched by channel name for targets no reference
// matched. Unreadable guides are reported in the result, not as an error.
func (b *Builder) Build(ctx context.Context, targets []Target, extra []string, dest string) (Result, error) {
	started := b.now()
	body, err := os.CreateTemp(filepath.Dir(dest), ".guide-body-*")
	if err != nil {
		return Result{}, err
	}
	defer func() {
		_ = body.Close()
		_ = os.Remove(body.Name())
	}()

	st := &build{
		Builder: b, targets: targets, body: body,
		matches: map[string]Match{}, errors: map[string]string{},
		ids: map[string]map[string]bool{}, names: map[string]map[string][]string{},
	}
	if err := st.byReference(ctx); err != nil {
		return Result{}, err
	}
	if err := st.byName(ctx, extra); err != nil {
		return Result{}, err
	}
	if err := st.byFallback(ctx); err != nil {
		return Result{}, err
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return Result{}, err
	}
	if err := st.write(dest, body); err != nil {
		return Result{}, err
	}

	res := Result{
		BuiltAt:  b.now(),
		Duration: b.now().Sub(started).Round(time.Millisecond).String(),
		Channels: len(targets),
		Matched:  len(st.matches),
		Matches:  st.matches,
		Errors:   st.errors,
	}
	for _, m := range st.matches {
		res.Programmes += m.Programmes
	}
	return res, nil
}

// byReference tries each target's references in order: in round r, every
// target still unmatched asks for its r-th reference.
func (st *build) byReference(ctx context.Context) error {
	for round := 0; ; round++ {
		// url -> source channel ID -> target IDs
		wants := map[string]map[string][]string{}
		var order []string
		for _, t := range st.targets {
			if _, done := st.matches[t.OutID]; done || round >= len(t.Refs) {
				continue
			}
			ref := t.Refs[round]
			if ref.URL == "" || ref.ChannelID == "" || !st.mayHave(ref) {
				continue
			}
			if wants[ref.URL] == nil {
				wants[ref.URL] = map[string][]string{}
				order = append(order, ref.URL)
			}
			wants[ref.URL][ref.ChannelID] = append(wants[ref.URL][ref.ChannelID], t.OutID)
		}
		if len(order) == 0 && !st.moreRounds(round) {
			return nil
		}
		for _, url := range order {
			byID := wants[url]
			match := func(ch xmltv.Channel) ([]string, bool) {
				if outs := byID[ch.ID]; len(outs) > 0 {
					return outs, true
				}
				return nil, false
			}
			if err := st.read(ctx, url, match, false); err != nil {
				return err
			}
		}
	}
}

// moreRounds reports whether any unmatched target has references past round.
func (st *build) moreRounds(round int) bool {
	for _, t := range st.targets {
		if _, done := st.matches[t.OutID]; !done && len(t.Refs) > round+1 {
			return true
		}
	}
	return false
}

// mayHave reports whether a guide could hold ref's channel: true unless the
// guide failed or was already read without it.
func (st *build) mayHave(ref catalog.GuideRef) bool {
	if _, failed := st.errors[ref.URL]; failed {
		return false
	}
	ids, read := st.ids[ref.URL]
	return !read || ids[ref.ChannelID]
}

// byName matches the remaining targets by display name against the extra
// guides and every guide already read.
func (st *build) byName(ctx context.Context, extra []string) error {
	pending := st.pending(nil)
	if len(pending) == 0 {
		return nil
	}

	var urls []string
	for _, url := range extra {
		if _, read := st.ids[url]; !read && !slices.Contains(urls, url) {
			urls = append(urls, url)
		}
	}
	for url, names := range st.names {
		for key := range pending {
			if len(names[key]) > 0 && !slices.Contains(urls, url) {
				urls = append(urls, url)
				break
			}
		}
	}
	slices.Sort(urls)
	for _, url := range urls {
		if err := st.readByName(ctx, url, nil); err != nil {
			return err
		}
	}
	return nil
}

// byFallback searches the fallback guides of each country that still has
// unmatched targets, stopping once the country's targets are all matched.
func (st *build) byFallback(ctx context.Context) error {
	if st.fallback == nil {
		return nil
	}
	var countries []string
	for _, t := range st.targets {
		if _, done := st.matches[t.OutID]; !done && t.Country != "" && !slices.Contains(countries, strings.ToUpper(t.Country)) {
			countries = append(countries, strings.ToUpper(t.Country))
		}
	}
	for _, country := range countries {
		inCountry := func(t Target) bool { return strings.EqualFold(t.Country, country) }
		for _, url := range st.fallback.Guides(ctx, country) {
			if len(st.pending(inCountry)) == 0 {
				break
			}
			if _, read := st.ids[url]; read {
				continue
			}
			if err := st.readByName(ctx, url, inCountry); err != nil {
				return err
			}
		}
	}
	return nil
}

// pending maps the match keys of unmatched targets (those keep allows, or
// all) to their IDs.
func (st *build) pending(keep func(Target) bool) map[string][]string {
	pending := map[string][]string{}
	for _, t := range st.targets {
		if _, done := st.matches[t.OutID]; done || (keep != nil && !keep(t)) {
			continue
		}
		for _, key := range targetKeys(t) {
			pending[key] = append(pending[key], t.OutID)
		}
	}
	return pending
}

// readByName reads url, matching unmatched targets (those keep allows, or
// all) by name or call sign.
func (st *build) readByName(ctx context.Context, url string, keep func(Target) bool) error {
	if _, failed := st.errors[url]; failed {
		return nil
	}
	pending := st.pending(keep)
	if len(pending) == 0 {
		return nil
	}
	claimed := map[string]bool{}
	match := func(ch xmltv.Channel) ([]string, bool) {
		var outs []string
		for _, n := range ch.Names {
			for _, key := range guideKeys(n) {
				for _, out := range pending[key] {
					if _, done := st.matches[out]; !done && !claimed[out] {
						claimed[out] = true
						outs = append(outs, out)
					}
				}
			}
		}
		return outs, len(outs) > 0
	}
	return st.read(ctx, url, match, true)
}

// read filters one guide into the body. match maps a guide channel to the
// targets it serves; matches with no programmes in range do not count.
func (st *build) read(ctx context.Context, url string, match func(xmltv.Channel) ([]string, bool), byName bool) error {
	path, err := st.getter.Get(ctx, url, st.maxAge)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		st.fail(url, err)
		return nil
	}
	rc, err := fetch.Open(path)
	if err != nil {
		st.fail(url, err)
		return nil
	}
	defer func() { _ = rc.Close() }()

	ids := map[string]bool{}
	names := map[string][]string{}
	sourceOf := map[string]string{} // target -> guide channel ID
	filter := xmltv.Filter{
		Since: st.now().Add(-st.past),
		Match: func(ch xmltv.Channel) []string {
			ids[ch.ID] = true
			for _, n := range ch.Names {
				for _, key := range guideKeys(n) {
					names[key] = append(names[key], ch.ID)
				}
			}
			outs, ok := match(ch)
			if !ok {
				return nil
			}
			var keep []string
			for _, out := range outs {
				if _, done := st.matches[out]; !done {
					sourceOf[out] = ch.ID
					keep = append(keep, out)
				}
			}
			return keep
		},
	}
	counts, err := filter.Run(rc, st.body)
	if err != nil {
		// Keep what was read before the damage.
		st.logger.Warn("guide partly unreadable", "url", url, "err", err)
	}
	st.ids[url], st.names[url] = ids, names
	for out, n := range counts {
		if n > 0 {
			st.matches[out] = Match{URL: url, ChannelID: sourceOf[out], ByName: byName, Programmes: n}
		}
	}
	st.logger.Debug("read guide", "url", url, "channels", len(ids), "matched", len(counts))
	return nil
}

func (st *build) fail(url string, err error) {
	st.errors[url] = err.Error()
	st.logger.Warn("guide unavailable", "url", url, "err", err)
}

// write assembles the final document: channels, then programmes.
func (st *build) write(dest string, body io.Reader) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".guide-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	gz, err := gzip.NewWriterLevel(tmp, gzip.BestSpeed)
	if err != nil {
		return err
	}
	w := xmltv.NewWriter(gz, st.generator)
	for _, t := range st.targets {
		names := []string{t.Name}
		if t.Number > 0 {
			names = append(names, strconv.Itoa(t.Number))
		}
		w.Channel(xmltv.OutChannel{ID: t.OutID, Names: names, Icon: t.Logo})
	}
	w.Programmes(body)
	if err := errors.Join(w.Close(), gz.Close(), tmp.Close()); err != nil {
		return fmt.Errorf("guide: write: %w", err)
	}
	return os.Rename(tmp.Name(), dest)
}

// Open returns the guide at path, decompressed.
func Open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{gz, closerFunc(func() error { return errors.Join(gz.Close(), f.Close()) })}, nil
}

type closerFunc func() error

func (c closerFunc) Close() error { return c() }
