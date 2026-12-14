// Package catalog stores every channel gathered from the sources, the
// user's lineup and settings in SQLite, and answers searches over them.
package catalog

import (
	"strings"
	"time"
)

// Source kinds.
const (
	KindM3U     = "m3u"
	KindIPTVOrg = "iptv-org"
)

// Stream statuses recorded by probing.
const (
	StatusOnline  = "online"
	StatusOffline = "offline"
	// StatusUnknown is the facet value for channels never probed.
	StatusUnknown = "unknown"
)

// Source is a playlist the catalog is built from.
type Source struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Kind     string `json:"kind"`
	URL      string `json:"url"`
	// GuideURL is an XMLTV guide for the source's channels, used in
	// addition to any the playlist advertises.
	GuideURL string `json:"guideUrl,omitempty"`
	// Country and Language are defaults for channels that declare none.
	Country  string `json:"country,omitempty"`
	Language string `json:"language,omitempty"`
	Builtin  bool   `json:"builtin"`
	Enabled  bool   `json:"enabled"`

	LastRefresh time.Time `json:"lastRefresh"`
	LastError   string    `json:"lastError,omitempty"`
	Channels    int       `json:"channels"`
}

// GuideRef names a channel in an XMLTV guide.
type GuideRef struct {
	URL       string `json:"url"`
	ChannelID string `json:"channelId"`
}

// Channel is one stream with everything known about it.
type Channel struct {
	ID         string `json:"id"`
	SourceID   string `json:"sourceId"`
	SourceName string `json:"sourceName"`
	Provider   string `json:"provider"`

	Name      string `json:"name"`
	TvgID     string `json:"tvgId,omitempty"`
	Logo      string `json:"logo,omitempty"`
	URL       string `json:"url"`
	Referrer  string `json:"referrer,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
	Group     string `json:"group,omitempty"`

	Categories []string `json:"categories,omitempty"`
	// Country is an ISO 3166-1 alpha-2 code, upper case.
	Country     string `json:"country,omitempty"`
	CountryName string `json:"countryName,omitempty"`
	// Languages are ISO 639-3 codes, with LanguageNames in the same order.
	Languages     []string `json:"languages,omitempty"`
	LanguageNames []string `json:"languageNames,omitempty"`
	// Quality is a label such as "1080p"; Height is its vertical
	// resolution, 0 when unknown.
	Quality string   `json:"quality,omitempty"`
	Height  int      `json:"height,omitempty"`
	NSFW    bool     `json:"nsfw,omitempty"`
	Network string   `json:"network,omitempty"`
	Website string   `json:"website,omitempty"`
	Labels  []string `json:"labels,omitempty"`

	GuideRefs []GuideRef `json:"guideRefs,omitempty"`

	Status    string     `json:"status,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
	LatencyMS int        `json:"latencyMs,omitempty"`
	Codecs    string     `json:"codecs,omitempty"`
}

// QualityBucket groups a height into the coarse classes used for filtering.
func QualityBucket(height int) string {
	switch {
	case height >= 2160:
		return "4K"
	case height >= 1080:
		return "1080p"
	case height >= 720:
		return "720p"
	case height > 0:
		return "SD"
	}
	return "Unknown"
}

// qualityText is what full-text search sees for a channel's quality, so
// both "1080p" and "fhd" or "hd" find it.
func qualityText(quality string, height int) string {
	words := []string{quality, QualityBucket(height)}
	switch {
	case height >= 2160:
		words = append(words, "uhd", "4k", "2160p")
	case height >= 1080:
		words = append(words, "fhd", "hd")
	case height >= 720:
		words = append(words, "hd")
	case height > 0:
		words = append(words, "sd")
	}
	return strings.Join(words, " ")
}

// ProbeResult is the outcome of checking a stream.
type ProbeResult struct {
	Status    string
	Height    int
	Codecs    string
	LatencyMS int
	CheckedAt time.Time
}
