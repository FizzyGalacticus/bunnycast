package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
)

// maxGuideRefs bounds how many guide candidates a channel keeps.
const maxGuideRefs = 4

// Reference is iptv-org's database of channels, feeds, logos, guides,
// countries and languages, used to fill in what playlists leave out.
// A nil *Reference is valid and enriches nothing beyond source defaults.
type Reference struct {
	countries    map[string]string // code -> name
	countryLangs map[string]string // country code -> primary language code
	languages    map[string]string // code -> name
	langByName   map[string]string // lower-case name -> code
	channels     map[string]refChannel
	byName       map[string][]string // normalized name -> channel IDs
	feeds        map[string]refFeed  // "channel@feed" -> feed
	mainFeed     map[string]string   // channel -> main feed ID
	logos        map[string]string   // "channel" or "channel@feed" -> URL
	guides       map[string][]catalog.GuideRef
	blocked      map[string]bool
}

type refChannel struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	AltNames   []string `json:"alt_names"`
	Network    string   `json:"network"`
	Country    string   `json:"country"`
	Categories []string `json:"categories"`
	NSFW       bool     `json:"is_nsfw"`
	Website    string   `json:"website"`
}

type refFeed struct {
	Channel   string   `json:"channel"`
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	IsMain    bool     `json:"is_main"`
	Languages []string `json:"languages"`
	Format    string   `json:"format"`
}

type refLogo struct {
	Channel string  `json:"channel"`
	Feed    *string `json:"feed"`
	InUse   bool    `json:"in_use"`
	URL     string  `json:"url"`
}

type refGuide struct {
	Channel *string `json:"channel"`
	Feed    *string `json:"feed"`
	Site    string  `json:"site"`
	SiteID  string  `json:"site_id"`
}

type refCountry struct {
	Code      string   `json:"code"`
	Name      string   `json:"name"`
	Languages []string `json:"languages"`
}

type refLanguage struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type refBlock struct {
	Channel string `json:"channel"`
}

func (r *Reference) load(ctx context.Context, l *Loader) error {
	*r = Reference{
		countries: map[string]string{}, countryLangs: map[string]string{}, languages: map[string]string{},
		langByName: map[string]string{}, channels: map[string]refChannel{}, byName: map[string][]string{},
		feeds: map[string]refFeed{}, mainFeed: map[string]string{}, logos: map[string]string{},
		guides: map[string][]catalog.GuideRef{}, blocked: map[string]bool{},
	}
	steps := []struct {
		file string
		fn   func(io.Reader) error
	}{
		{"countries.json", r.loadCountries},
		{"languages.json", r.loadLanguages},
		{"channels.json", r.loadChannels},
		{"feeds.json", r.loadFeeds},
		{"logos.json", r.loadLogos},
		{"guides.json", r.loadGuides},
		{"blocklist.json", r.loadBlocklist},
	}
	for _, step := range steps {
		if err := l.withAPIFile(ctx, l.apiBase, step.file, step.fn); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reference) loadCountries(rd io.Reader) error {
	return decodeArray(rd, func(c refCountry) {
		r.countries[c.Code] = c.Name
		if len(c.Languages) > 0 {
			r.countryLangs[c.Code] = c.Languages[0]
		}
	})
}

func (r *Reference) loadLanguages(rd io.Reader) error {
	return decodeArray(rd, func(lang refLanguage) {
		r.languages[lang.Code] = lang.Name
		r.langByName[strings.ToLower(lang.Name)] = lang.Code
	})
}

func (r *Reference) loadChannels(rd io.Reader) error {
	return decodeArray(rd, func(c refChannel) {
		r.channels[c.ID] = c
		for _, n := range append([]string{c.Name}, c.AltNames...) {
			key := NormalizeName(n)
			if key != "" && !slices.Contains(r.byName[key], c.ID) {
				r.byName[key] = append(r.byName[key], c.ID)
			}
		}
	})
}

func (r *Reference) loadFeeds(rd io.Reader) error {
	return decodeArray(rd, func(f refFeed) {
		r.feeds[f.Channel+"@"+f.ID] = f
		if f.IsMain {
			r.mainFeed[f.Channel] = f.ID
		}
	})
}

func (r *Reference) loadLogos(rd io.Reader) error {
	return decodeArray(rd, func(lg refLogo) {
		key := lg.Channel
		if lg.Feed != nil && *lg.Feed != "" {
			key += "@" + *lg.Feed
		}
		// Keep the first logo, unless a later one is the one in use.
		if _, ok := r.logos[key]; !ok || lg.InUse {
			r.logos[key] = lg.URL
		}
	})
}

func (r *Reference) loadGuides(rd io.Reader) error {
	return decodeArray(rd, func(g refGuide) {
		if g.Channel == nil || *g.Channel == "" {
			return
		}
		ref, ok := hostedGuide(g.Site, g.SiteID)
		if !ok {
			return
		}
		keys := []string{*g.Channel}
		if g.Feed != nil && *g.Feed != "" {
			keys = append(keys, *g.Channel+"@"+*g.Feed)
		}
		for _, k := range keys {
			if len(r.guides[k]) < maxGuideRefs && !slices.Contains(r.guides[k], ref) {
				r.guides[k] = append(r.guides[k], ref)
			}
		}
	})
}

func (r *Reference) loadBlocklist(rd io.Reader) error {
	return decodeArray(rd, func(b refBlock) { r.blocked[b.Channel] = true })
}

// hostedGuide maps an iptv-org guide entry to a ready-made XMLTV file. Most
// guide sites must be scraped with iptv-org's grabber, but a few publish
// files whose channel IDs the entry names, as "<file>#<channel id>".
func hostedGuide(site, siteID string) (catalog.GuideRef, bool) {
	file, channel, ok := strings.Cut(siteID, "#")
	if !ok || file == "" || channel == "" {
		return catalog.GuideRef{}, false
	}
	switch site {
	case "epgshare01.online":
		return catalog.GuideRef{URL: "https://epgshare01.online/epgshare01/epg_ripper_" + file + ".xml.gz", ChannelID: channel}, true
	case "i.mjh.nz":
		return catalog.GuideRef{URL: "https://i.mjh.nz/" + file + ".xml.gz", ChannelID: channel}, true
	}
	return catalog.GuideRef{}, false
}

// decodeArray streams a JSON array, calling fn for each element, so large
// files are never held in memory whole.
func decodeArray[T any](rd io.Reader, fn func(T)) error {
	dec := json.NewDecoder(rd)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return errors.New("expected a JSON array")
	}
	for dec.More() {
		var v T
		if err := dec.Decode(&v); err != nil {
			return err
		}
		fn(v)
	}
	_, err = dec.Token()
	return err
}

// withAPIFile downloads one file of the iptv-org API and passes it to fn.
func (l *Loader) withAPIFile(ctx context.Context, base, file string, fn func(io.Reader) error) error {
	url := strings.TrimSuffix(base, "/") + "/" + file
	path, err := l.getter.Get(ctx, url, l.maxAge)
	if err != nil {
		return err
	}
	rc, err := fetch.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	if err := fn(rc); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	return nil
}

// Blocked reports whether iptv-org lists a channel as removed on request.
func (r *Reference) Blocked(tvgID string) bool {
	if r == nil {
		return false
	}
	base, _, _ := strings.Cut(tvgID, "@")
	return r.blocked[base]
}

// CountryName returns a country's English name.
func (r *Reference) CountryName(code string) string {
	if r == nil {
		return ""
	}
	return r.countries[code]
}

// LanguageCode resolves a language given as a code or an English name.
func (r *Reference) LanguageCode(s string) string {
	s = strings.TrimSpace(s)
	if r == nil || s == "" {
		return ""
	}
	if _, ok := r.languages[strings.ToLower(s)]; ok {
		return strings.ToLower(s)
	}
	return r.langByName[strings.ToLower(s)]
}

// Enrich fills in what a channel lacks from iptv-org's record of it, found
// by tvg-id or else by name within the channel's country, then from the
// source's defaults.
func (r *Reference) Enrich(c *catalog.Channel, src catalog.Source) {
	if r != nil {
		if id, feed := r.match(c); id != "" {
			r.fill(c, id, feed)
		}
	}
	if c.Country == "" {
		c.Country = src.Country
	}
	if len(c.Languages) == 0 {
		lang := src.Language
		if lang == "" && r != nil {
			lang = r.countryLangs[c.Country]
		}
		if lang != "" {
			c.Languages = []string{lang}
		}
	}
	r.names(c)
}

// match finds the iptv-org channel and feed for c.
func (r *Reference) match(c *catalog.Channel) (string, string) {
	if c.TvgID != "" {
		id, feed, _ := strings.Cut(c.TvgID, "@")
		if _, ok := r.channels[id]; ok {
			return id, feed
		}
	}
	candidates := r.byName[NormalizeName(c.Name)]
	country := c.Country
	var only string
	for _, id := range candidates {
		ch := r.channels[id]
		if country != "" && strings.EqualFold(ch.Country, country) {
			return id, ""
		}
		if only == "" {
			only = id
		}
	}
	if country == "" && len(candidates) == 1 {
		return only, ""
	}
	return "", ""
}

func (r *Reference) fill(c *catalog.Channel, id, feedID string) {
	ch := r.channels[id]
	if feedID == "" {
		feedID = r.mainFeed[id]
	}
	feed, hasFeed := r.feeds[id+"@"+feedID]

	if c.Country == "" {
		c.Country = ch.Country
	}
	if len(c.Categories) == 0 {
		c.Categories = ch.Categories
	}
	c.NSFW = c.NSFW || ch.NSFW
	if c.Network == "" {
		c.Network = ch.Network
	}
	if c.Website == "" {
		c.Website = ch.Website
	}
	if c.Logo == "" {
		c.Logo = r.logos[id+"@"+feedID]
		if c.Logo == "" {
			c.Logo = r.logos[id]
		}
	}
	if hasFeed {
		if len(c.Languages) == 0 {
			c.Languages = slices.Clone(feed.Languages)
		}
		if c.Height == 0 {
			c.Quality, c.Height = ParseQuality(feed.Format)
		}
	}
	refs := r.guides[id+"@"+feedID]
	if len(refs) == 0 {
		refs = r.guides[id]
	}
	for _, ref := range refs {
		if len(c.GuideRefs) < maxGuideRefs+1 && !slices.Contains(c.GuideRefs, ref) {
			c.GuideRefs = append(c.GuideRefs, ref)
		}
	}
}

// names sets display names for the channel's country and languages.
func (r *Reference) names(c *catalog.Channel) {
	c.Country = strings.ToUpper(c.Country)
	c.CountryName = r.CountryName(c.Country)
	c.LanguageNames = make([]string, len(c.Languages))
	for i, code := range c.Languages {
		name := code
		if r != nil && r.languages[code] != "" {
			name = r.languages[code]
		}
		// Names are stored comma separated, so keep commas out of them.
		c.LanguageNames[i] = strings.ReplaceAll(name, ",", "")
	}
}
