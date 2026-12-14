package aggregator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/guide"
	"github.com/FizzyGalacticus/bunnycast/internal/m3u"
	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
)

// Status reports background work.
type Status struct {
	Refresh RefreshStatus `json:"refresh"`
	Guide   GuideStatus   `json:"guide"`
	Check   CheckStatus   `json:"check"`
}

// RefreshStatus reports source refreshes.
type RefreshStatus struct {
	Running  bool       `json:"running"`
	Started  *time.Time `json:"started,omitempty"`
	Finished *time.Time `json:"finished,omitempty"`
	Done     int        `json:"done"`
	Total    int        `json:"total"`
	Errors   []string   `json:"errors,omitempty"`
}

// GuideStatus reports guide builds.
type GuideStatus struct {
	Running bool          `json:"running"`
	Last    *guide.Result `json:"last,omitempty"`
	Error   string        `json:"error,omitempty"`
}

// CheckStatus reports stream checks.
type CheckStatus struct {
	Running  bool       `json:"running"`
	Started  *time.Time `json:"started,omitempty"`
	Finished *time.Time `json:"finished,omitempty"`
	Done     int        `json:"done"`
	Total    int        `json:"total"`
	Online   int        `json:"online"`
}

// Stream modes for the generated playlist.
const (
	// StreamDirect puts each upstream URL in the playlist.
	StreamDirect = "direct"
	// StreamRedirect points the playlist at this server, which redirects
	// to the current upstream URL. The playlist then stays valid when
	// sources change their URLs.
	StreamRedirect = "redirect"
	// StreamTranscode re-encodes every channel to H.264/AAC through this
	// server, so the media server only remuxes. Needs ffmpeg.
	StreamTranscode = "transcode"
	// StreamAuto re-encodes only channels whose probed codecs are not
	// H.264/AAC and plays the rest directly. Needs ffmpeg.
	StreamAuto = "auto"
)

var streamModes = []string{StreamDirect, StreamRedirect, StreamTranscode, StreamAuto}

// ErrStreamMode reports an unknown stream mode.
var ErrStreamMode = fmt.Errorf("stream mode must be one of %s", strings.Join(streamModes, ", "))

// ErrNoTranscoder reports a transcoding stream mode on a server that
// cannot transcode.
var ErrNoTranscoder = errors.New("transcoding needs ffmpeg, which this server does not have")

// NeedsTranscoder reports whether a stream mode sends channels through the
// transcoder.
func NeedsTranscoder(mode string) bool {
	return mode == StreamTranscode || mode == StreamAuto
}

const settingsKey = "settings"

// Settings are the user's output preferences.
type Settings struct {
	// StartNumber is the first channel number.
	StartNumber int `json:"startNumber"`
	// StreamMode is StreamDirect or StreamRedirect.
	StreamMode string `json:"streamMode"`
	// ExtraGuides are XMLTV URLs searched by channel name for lineup
	// channels no reference matched.
	ExtraGuides []string `json:"extraGuides"`
}

func defaultSettings() Settings {
	return Settings{StartNumber: 1, StreamMode: StreamDirect, ExtraGuides: []string{}}
}

// Settings returns the current settings.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	raw, err := s.store.Setting(ctx, settingsKey, "")
	if err != nil {
		return defaultSettings(), err
	}
	return decodeSettings(raw), nil
}

// decodeSettings reads stored settings; unset or unreadable settings fall
// back to the defaults.
func decodeSettings(raw string) Settings {
	st := defaultSettings()
	if raw == "" || json.Unmarshal([]byte(raw), &st) != nil {
		return defaultSettings()
	}
	return st
}

// SaveSettings validates and stores settings, then rebuilds the guide.
func (s *Service) SaveSettings(ctx context.Context, st Settings) (Settings, error) {
	if st.StartNumber < 1 {
		return Settings{}, errors.New("start number must be at least 1")
	}
	if !slices.Contains(streamModes, st.StreamMode) {
		return Settings{}, ErrStreamMode
	}
	guides := []string{}
	for _, g := range st.ExtraGuides {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if err := validURL(g); err != nil {
			return Settings{}, fmt.Errorf("guide %q: %w", g, err)
		}
		guides = append(guides, g)
	}
	st.ExtraGuides = guides
	b, err := json.Marshal(st)
	if err != nil {
		return Settings{}, err
	}
	if err := s.store.SetSetting(ctx, settingsKey, string(b)); err != nil {
		return Settings{}, err
	}
	s.RequestGuide()
	return st, nil
}

// LineupItem is a lineup entry with its guide match.
type LineupItem struct {
	catalog.LineupEntry
	Guide *guide.Match `json:"guide,omitempty"`
}

// Lineup returns the lineup with each channel's guide match from the last
// build.
func (s *Service) Lineup(ctx context.Context) ([]LineupItem, error) {
	st, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := s.store.Lineup(ctx, st.StartNumber)
	if err != nil {
		return nil, err
	}
	last := s.Status().Guide.Last
	items := make([]LineupItem, len(entries))
	for i, e := range entries {
		items[i] = LineupItem{LineupEntry: e}
		if last != nil {
			if m, ok := last.Matches[e.Channel.ID]; ok {
				items[i].Guide = &m
			}
		}
	}
	return items, nil
}

// WritePlaylist writes the lineup as an M3U playlist. baseURL is how media
// servers reach this application, e.g. "http://192.168.1.10:8080". mode
// overrides the stream mode from the settings for this playlist only;
// empty uses the settings. Asking for a transcoding mode on a server that
// cannot transcode returns ErrNoTranscoder.
func (s *Service) WritePlaylist(ctx context.Context, w io.Writer, baseURL, mode string) error {
	if mode != "" && !slices.Contains(streamModes, mode) {
		return ErrStreamMode
	}
	if NeedsTranscoder(mode) && !s.canTranscode {
		return ErrNoTranscoder
	}
	st, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	if mode == "" {
		mode = st.StreamMode
	}
	entries, err := s.store.Lineup(ctx, st.StartNumber)
	if err != nil {
		return err
	}
	guideURL := baseURL + "/guide.xml"
	pw := m3u.NewWriter(w, m3u.Attr{Key: "x-tvg-url", Value: guideURL}, m3u.Attr{Key: "url-tvg", Value: guideURL})
	for _, e := range entries {
		c := e.Channel
		item := m3u.Item{URL: c.URL, Referrer: c.Referrer, UserAgent: c.UserAgent}
		switch {
		case s.transcodes(mode, e):
			// This server fetches the upstream itself, headers included.
			item = m3u.Item{URL: baseURL + "/transcode/" + c.ID}
		case mode == StreamRedirect:
			item.URL = baseURL + "/stream/" + c.ID
		}
		item.Title = e.Name()
		item.Attrs = []m3u.Attr{
			{Key: "channel-id", Value: c.ID},
			{Key: "tvg-id", Value: c.ID},
			{Key: "tvg-name", Value: e.Name()},
			{Key: "tvg-chno", Value: strconv.Itoa(e.Number)},
			{Key: "channel-number", Value: strconv.Itoa(e.Number)},
			{Key: "tvg-logo", Value: e.Logo()},
			{Key: "group-title", Value: e.Group()},
			{Key: "tvg-country", Value: c.Country},
			{Key: "tvg-language", Value: strings.Join(c.LanguageNames, ";")},
		}
		pw.Write(item)
	}
	return pw.Close()
}

// transcodes reports whether a lineup channel goes through the transcoder
// under a stream mode: the channel's own choice wins over the mode, and
// nothing is transcoded on a server that cannot.
func (s *Service) transcodes(mode string, e catalog.LineupEntry) bool {
	if !s.canTranscode {
		return false
	}
	switch e.Override.Transcode {
	case catalog.TranscodeAlways:
		return true
	case catalog.TranscodeNever:
		return false
	}
	return mode == StreamTranscode || mode == StreamAuto && !transcode.Compatible(e.Channel.Codecs)
}

// StreamChannel returns a channel's current upstream details.
func (s *Service) StreamChannel(ctx context.Context, id string) (catalog.Channel, error) {
	chans, err := s.store.Channels(ctx, []string{id})
	if err != nil {
		return catalog.Channel{}, err
	}
	if c, ok := chans[id]; ok {
		return c, nil
	}
	// A lineup channel its source dropped still plays from its snapshot.
	entries, err := s.store.Lineup(ctx, 1)
	if err != nil {
		return catalog.Channel{}, err
	}
	for _, e := range entries {
		if e.Channel.ID == id {
			return e.Channel, nil
		}
	}
	return catalog.Channel{}, catalog.ErrNotFound
}
