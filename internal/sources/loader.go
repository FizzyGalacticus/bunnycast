package sources

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
	"github.com/FizzyGalacticus/bunnycast/internal/m3u"
)

// maxHeaderGuides is how many guide URLs a playlist header may list before
// they are treated as a catch-all list rather than the playlist's own guide.
const maxHeaderGuides = 3

// Option configures a Loader.
type Option func(*Loader)

// WithAPIBase overrides the iptv-org API location used for enrichment.
func WithAPIBase(url string) Option {
	return func(l *Loader) { l.apiBase = url }
}

// WithMaxAge sets how long downloads are reused without asking the server.
func WithMaxAge(d time.Duration) Option {
	return func(l *Loader) { l.maxAge = d }
}

// WithLogger sets the logger.
func WithLogger(lg *slog.Logger) Option {
	return func(l *Loader) { l.logger = lg }
}

// Loader downloads sources and converts them to catalog channels.
type Loader struct {
	getter  fetch.Getter
	apiBase string
	maxAge  time.Duration
	logger  *slog.Logger
}

// NewLoader returns a Loader that downloads through getter.
func NewLoader(getter fetch.Getter, opts ...Option) *Loader {
	l := &Loader{
		getter:  getter,
		apiBase: DefaultIPTVOrgAPI,
		maxAge:  30 * time.Minute,
		logger:  slog.New(slog.DiscardHandler),
	}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

// Reference downloads iptv-org's database for enrichment.
func (l *Loader) Reference(ctx context.Context) (*Reference, error) {
	r := &Reference{}
	if err := r.load(ctx, l); err != nil {
		return nil, fmt.Errorf("iptv-org reference: %w", err)
	}
	return r, nil
}

// Fetch downloads a source and returns its channels. ref may be nil.
func (l *Loader) Fetch(ctx context.Context, src catalog.Source, ref *Reference) ([]catalog.Channel, error) {
	switch src.Kind {
	case catalog.KindIPTVOrg:
		return l.fetchIPTVOrg(ctx, src, ref)
	case catalog.KindM3U:
		return l.fetchM3U(ctx, src, ref)
	}
	return nil, fmt.Errorf("unknown source kind %q", src.Kind)
}

func (l *Loader) fetchM3U(ctx context.Context, src catalog.Source, ref *Reference) ([]catalog.Channel, error) {
	path, err := l.getter.Get(ctx, src.URL, l.maxAge)
	if err != nil {
		return nil, err
	}
	rc, err := fetch.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return ParsePlaylist(rc, src, ref)
}

// ParsePlaylist converts an M3U playlist to channels.
func ParsePlaylist(r io.Reader, src catalog.Source, ref *Reference) ([]catalog.Channel, error) {
	p, err := m3u.Parse(r)
	if err != nil {
		return nil, err
	}
	guides := p.GuideURLs()
	if len(guides) > maxHeaderGuides {
		guides = nil
	}
	if src.GuideURL != "" {
		guides = append([]string{src.GuideURL}, guides...)
	}

	ids := newIDAssigner(src.ID)
	chans := make([]catalog.Channel, 0, len(p.Entries))
	for _, e := range p.Entries {
		c, ok := entryChannel(e, src, ref, guides)
		if !ok {
			continue
		}
		id, ok := ids.assign(orDefault(c.TvgID, c.Name), c.URL)
		if !ok {
			continue
		}
		c.ID = id
		chans = append(chans, c)
	}
	return chans, nil
}

func entryChannel(e m3u.Entry, src catalog.Source, ref *Reference, guides []string) (catalog.Channel, bool) {
	if e.URL == "" {
		return catalog.Channel{}, false
	}
	title := orDefault(e.Title, e.Attr("tvg-name"))
	name, labels, quality, height := cleanTitle(title)
	if name == "" {
		return catalog.Channel{}, false
	}
	c := catalog.Channel{
		SourceID:  src.ID,
		Name:      name,
		TvgID:     e.Attr("tvg-id"),
		Logo:      e.Attr("tvg-logo", "logo"),
		URL:       e.URL,
		Referrer:  e.Referrer,
		UserAgent: e.UserAgent,
		Group:     e.GroupTitle(),
		Country:   firstOf(splitAny(e.Attr("tvg-country"))),
		Labels:    labels,
		Quality:   quality,
		Height:    height,
	}
	if ref.Blocked(c.TvgID) {
		return catalog.Channel{}, false
	}
	if c.Height == 0 {
		c.Quality, c.Height = ParseQuality(e.Attr("tvg-quality", "quality"))
	}
	if c.Height == 0 {
		// Names such as "Telecinco HD" or "Movies 4K" hint at quality.
		c.Quality, c.Height = ParseQuality(name)
	}
	for _, lang := range splitAny(e.Attr("tvg-language", "language")) {
		if code := ref.LanguageCode(lang); code != "" {
			c.Languages = append(c.Languages, code)
		}
	}
	if c.TvgID != "" {
		for _, g := range guides {
			c.GuideRefs = append(c.GuideRefs, catalog.GuideRef{URL: g, ChannelID: c.TvgID})
		}
	}
	ref.Enrich(&c, src)
	return c, true
}

type iptvOrgStream struct {
	Channel   *string  `json:"channel"`
	Feed      *string  `json:"feed"`
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	Quality   *string  `json:"quality"`
	Labels    []string `json:"labels"`
	UserAgent *string  `json:"user_agent"`
	Referrer  *string  `json:"referrer"`
}

func (l *Loader) fetchIPTVOrg(ctx context.Context, src catalog.Source, ref *Reference) ([]catalog.Channel, error) {
	ids := newIDAssigner(src.ID)
	var chans []catalog.Channel
	err := l.withAPIFile(ctx, src.URL, "streams.json", func(rd io.Reader) error {
		return decodeArray(rd, func(s iptvOrgStream) {
			c, ok := streamChannel(s, src, ref)
			if !ok {
				return
			}
			key := orDefault(c.TvgID, c.Name)
			if id, ok := ids.assign(key+"|"+c.Quality, c.URL); ok {
				c.ID = id
				chans = append(chans, c)
			}
		})
	})
	return chans, err
}

func streamChannel(s iptvOrgStream, src catalog.Source, ref *Reference) (catalog.Channel, bool) {
	if s.URL == "" {
		return catalog.Channel{}, false
	}
	c := catalog.Channel{
		SourceID:  src.ID,
		URL:       s.URL,
		Labels:    s.Labels,
		UserAgent: deref(s.UserAgent),
		Referrer:  deref(s.Referrer),
	}
	c.Name, _, _, _ = cleanTitle(s.Title)
	if s.Channel != nil && *s.Channel != "" {
		c.TvgID = *s.Channel
		if s.Feed != nil && *s.Feed != "" {
			c.TvgID += "@" + *s.Feed
		}
	}
	if ref.Blocked(c.TvgID) {
		return catalog.Channel{}, false
	}
	c.Quality, c.Height = ParseQuality(deref(s.Quality))
	if c.Name == "" && ref != nil {
		id, _, _ := strings.Cut(c.TvgID, "@")
		c.Name = ref.channels[id].Name
	}
	if c.Name == "" {
		return catalog.Channel{}, false
	}
	ref.Enrich(&c, src)
	return c, true
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func firstOf(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[0]
}
