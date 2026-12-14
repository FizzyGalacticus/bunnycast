package sources

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
)

func newLoader(t *testing.T) (*Loader, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.FileServer(http.Dir("testdata")))
	t.Cleanup(srv.Close)
	cache, err := fetch.New(t.TempDir())
	require.NoError(t, err)
	return NewLoader(cache, WithAPIBase(srv.URL+"/api")), srv
}

func byName(chans []catalog.Channel) map[string]catalog.Channel {
	out := map[string]catalog.Channel{}
	for _, c := range chans {
		if _, dup := out[c.Name]; !dup {
			out[c.Name] = c
		}
	}
	return out
}

func TestIPTVOrgSource(t *testing.T) {
	l, srv := newLoader(t)
	ctx := context.Background()
	ref, err := l.Reference(ctx)
	require.NoError(t, err)

	src := catalog.Source{ID: "iptv-org", Kind: catalog.KindIPTVOrg, URL: srv.URL + "/api"}
	chans, err := l.Fetch(ctx, src, ref)
	require.NoError(t, err)
	require.Len(t, chans, 4, "blocked channel is dropped")

	// Two CNN streams of the same feed get distinct IDs.
	assert.NotEqual(t, chans[0].ID, chans[1].ID)
	assert.True(t, strings.HasPrefix(chans[0].ID, "iptv-org-"))

	cnn := chans[0]
	assert.Equal(t, "CNN East", cnn.Name)
	assert.Equal(t, "CNN.us@East", cnn.TvgID)
	assert.Equal(t, "1080p", cnn.Quality)
	assert.Equal(t, 1080, cnn.Height)
	assert.Equal(t, "US", cnn.Country)
	assert.Equal(t, "United States", cnn.CountryName)
	assert.Equal(t, []string{"eng"}, cnn.Languages)
	assert.Equal(t, []string{"English"}, cnn.LanguageNames)
	assert.Equal(t, []string{"news"}, cnn.Categories)
	assert.Equal(t, "https://logo/cnn.png", cnn.Logo, "the logo in use wins")
	assert.Equal(t, "https://ref/", cnn.Referrer)
	assert.Equal(t, []catalog.GuideRef{{URL: "https://epgshare01.online/epgshare01/epg_ripper_US1.xml.gz", ChannelID: "CNN.us"}}, cnn.GuideRefs)

	assert.Equal(t, []string{"Geo-blocked"}, chans[1].Labels)
	assert.Equal(t, "UA", chans[1].UserAgent)

	t5 := chans[2]
	assert.Equal(t, "576i", t5.Quality, "quality from the feed format when the stream has none")
	assert.Equal(t, []string{"spa"}, t5.Languages)
	assert.Equal(t, "https://logo/t5.png", t5.Logo)
	assert.Equal(t, "https://i.mjh.nz/PlutoTV/es.xml.gz", t5.GuideRefs[0].URL)

	local := chans[3]
	assert.Equal(t, "Local Access", local.Name)
	assert.Equal(t, "480p", local.Quality)
	assert.Empty(t, local.Languages)
}

func TestM3USourceEnrichment(t *testing.T) {
	l, srv := newLoader(t)
	ctx := context.Background()
	ref, err := l.Reference(ctx)
	require.NoError(t, err)

	src := catalog.Source{ID: "fast", Kind: catalog.KindM3U, URL: srv.URL + "/playlist.m3u", Country: "ES"}
	chans, err := l.Fetch(ctx, src, ref)
	require.NoError(t, err)
	require.Len(t, chans, 4, "exact duplicates and blocked channels are dropped")

	got := byName(chans)
	cnn := got["CNN"]
	assert.Equal(t, "720p", cnn.Quality)
	assert.Equal(t, []string{"Geo-blocked"}, cnn.Labels)
	assert.Equal(t, "US", cnn.Country, "tvg-country beats the source default")
	assert.Equal(t, "Warner", cnn.Network)
	assert.Equal(t, []catalog.GuideRef{
		{URL: "https://guide.example/us.xml.gz", ChannelID: "CNN.us@East"},
		{URL: "https://epgshare01.online/epgshare01/epg_ripper_US1.xml.gz", ChannelID: "CNN.us"},
	}, cnn.GuideRefs, "the playlist's own guide first, then iptv-org's")

	t5 := got["Telecinco HD"]
	assert.Equal(t, "HD", t5.Quality)
	assert.Equal(t, 720, t5.Height)
	assert.Equal(t, "https://logo/fast.png", t5.Logo, "the playlist logo is kept")
	assert.Equal(t, []string{"general"}, t5.Categories, "matched to iptv-org by name and country")
	assert.Equal(t, []string{"spa"}, t5.Languages)

	film := got["Le Film"]
	assert.Equal(t, []string{"fra"}, film.Languages, "tvg-language by name")
	assert.Equal(t, []string{"French"}, film.LanguageNames)
	assert.Equal(t, "ES", film.Country, "source default country")
	assert.Empty(t, film.GuideRefs, "no tvg-id, no guide reference")
}

func TestNilReference(t *testing.T) {
	f, err := os.Open("testdata/playlist.m3u")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	chans, err := ParsePlaylist(f, catalog.Source{ID: "x", Country: "us", Language: "eng"}, nil)
	require.NoError(t, err)
	require.Len(t, chans, 5, "without a reference nothing is blocked")
	assert.Equal(t, "US", chans[0].Country)
	assert.Equal(t, []string{"eng"}, chans[1].Languages)
	assert.Equal(t, []string{"eng"}, chans[1].LanguageNames)
}

func TestParseQuality(t *testing.T) {
	tests := map[string]struct {
		label  string
		height int
	}{
		"1080p":           {"1080p", 1080},
		"CNN (576i)":      {"576i", 576},
		"Movies 4K":       {"4K", 2160},
		"UHD":             {"4K", 2160},
		"Sports FHD":      {"1080p", 1080},
		"News HD":         {"HD", 720},
		"SD":              {"SD", 480},
		"Channel 9":       {"", 0},
		"HDTV":            {"", 0},
		"99999p":          {"", 0},
		"ESPN2 720p feed": {"720p", 720},
	}
	for in, want := range tests {
		label, h := ParseQuality(in)
		assert.Equal(t, want.label, label, in)
		assert.Equal(t, want.height, h, in)
	}
}

func TestCleanTitle(t *testing.T) {
	name, labels, q, h := cleanTitle("BBC One (1080p) [Geo-blocked] [Not 24/7] (London) Ⓖ Ⓢ")
	assert.Equal(t, "BBC One (London)", name)
	assert.Equal(t, []string{"Geo-blocked", "Geo-blocked", "Not 24/7"}, labels)
	assert.Equal(t, "1080p", q)
	assert.Equal(t, 1080, h)
}

func TestNormalizeName(t *testing.T) {
	assert.Equal(t, "cnninternational", NormalizeName("CNN International HD (Europe)"))
	assert.Equal(t, "telecinco", NormalizeName("Telecinco 1080p"))
	assert.Equal(t, "café", NormalizeName("Café!"))
}

func TestBuiltins(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Builtins() {
		assert.False(t, seen[s.ID], "duplicate id %s", s.ID)
		seen[s.ID] = true
		assert.NotEmpty(t, s.URL)
		assert.Contains(t, []string{catalog.KindM3U, catalog.KindIPTVOrg}, s.Kind)
	}
	assert.True(t, seen["pluto-us"])
	assert.True(t, seen["iptv-org"])
}
