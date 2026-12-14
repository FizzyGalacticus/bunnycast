package catalog

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

var (
	srcA = Source{ID: "a", Name: "Alpha TV", Provider: "Alpha", Kind: KindM3U, URL: "http://a/list.m3u", Enabled: true}
	srcB = Source{ID: "b", Name: "Beta", Provider: "Beta", Kind: KindM3U, URL: "http://b/list.m3u", Enabled: true}
)

func seed(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, s.SyncBuiltins(ctx, []Source{srcA, srcB}))
	require.NoError(t, s.ReplaceSource(ctx, srcA, []Channel{
		{ID: "a1", Name: "CNN International", TvgID: "CNNInternational.us", URL: "http://s/cnn", Group: "News",
			Categories: []string{"news"}, Country: "US", CountryName: "United States",
			Languages: []string{"eng"}, LanguageNames: []string{"English"}, Quality: "1080p", Height: 1080,
			GuideRefs: []GuideRef{{URL: "http://g/us.xml", ChannelID: "CNN.us"}}},
		{ID: "a2", Name: "Canal 24 Horas", URL: "http://s/24h", Categories: []string{"news"},
			Country: "ES", CountryName: "Spain", Languages: []string{"spa"}, LanguageNames: []string{"Spanish"},
			Quality: "720p", Height: 720},
		{ID: "a3", Name: "Late Night", URL: "http://s/x", NSFW: true},
	}))
	require.NoError(t, s.ReplaceSource(ctx, srcB, []Channel{
		{ID: "b1", Name: "Cartoon Classics", URL: "http://s/cc", Categories: []string{"animation", "kids"},
			Country: "US", CountryName: "United States", Languages: []string{"eng", "spa"},
			LanguageNames: []string{"English", "Spanish"}},
	}))
}

func ids(p Page) []string {
	out := make([]string, len(p.Items))
	for i, r := range p.Items {
		out[i] = r.ID
	}
	return out
}

func TestSearch(t *testing.T) {
	s := openStore(t)
	seed(t, s)
	ctx := context.Background()

	tests := []struct {
		name string
		q    Query
		want []string
	}{
		{"all, sorted by name, nsfw hidden", Query{}, []string{"a2", "b1", "a1"}},
		{"nsfw included", Query{IncludeNSFW: true}, []string{"a2", "b1", "a1", "a3"}},
		{"adult only", Query{AdultOnly: true}, []string{"a3"}},
		{"adult search term finds hidden channels", Query{Text: "adult"}, []string{"a3"}},
		{"adult term with other words", Query{Text: "NSFW late"}, []string{"a3"}},
		{"prefix text", Query{Text: "cnn"}, []string{"a1"}},
		{"language name is searchable", Query{Text: "spanish", Sort: "name"}, []string{"a2", "b1"}},
		{"language code is searchable", Query{Text: "spa", Sort: "name"}, []string{"a2", "b1"}},
		{"quality is searchable", Query{Text: "1080p"}, []string{"a1"}},
		{"hd matches 720p and 1080p", Query{Text: "hd", Sort: "name"}, []string{"a2", "a1"}},
		{"country name is searchable", Query{Text: "spain"}, []string{"a2"}},
		{"source is searchable", Query{Text: "beta"}, []string{"b1"}},
		{"all words must match", Query{Text: "news spain"}, []string{"a2"}},
		{"fts operators are neutralised", Query{Text: `cnn OR "`}, nil},
		{"language filter", Query{Languages: []string{"eng"}}, []string{"b1", "a1"}},
		{"language none", Query{Languages: []string{LanguageNone}, IncludeNSFW: true}, []string{"a3"}},
		{"quality filter", Query{Qualities: []string{"720p", "Unknown"}}, []string{"a2", "b1"}},
		{"category filter", Query{Categories: []string{"kids"}}, []string{"b1"}},
		{"country filter", Query{Countries: []string{"US"}}, []string{"b1", "a1"}},
		{"source filter", Query{Sources: []string{"b"}}, []string{"b1"}},
		{"status unknown", Query{Statuses: []string{StatusUnknown}}, []string{"a2", "b1", "a1"}},
		{"quality sort desc", Query{Sort: "quality", Desc: true}, []string{"a1", "a2", "b1"}},
		{"paging", Query{Limit: 1, Offset: 1}, []string{"b1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := s.Search(ctx, tt.q)
			require.NoError(t, err)
			if tt.want == nil {
				tt.want = []string{}
			}
			assert.Equal(t, tt.want, ids(page))
		})
	}

	page, err := s.Search(ctx, Query{Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, 3, page.Total)

	page, err = s.Search(ctx, Query{Text: "cnn"})
	require.NoError(t, err)
	got := page.Items[0].Channel
	assert.Equal(t, "United States", got.CountryName)
	assert.Equal(t, []string{"English"}, got.LanguageNames)
	assert.Equal(t, []GuideRef{{URL: "http://g/us.xml", ChannelID: "CNN.us"}}, got.GuideRefs)
	assert.Equal(t, "Alpha TV", got.SourceName)
}

func TestDisabledSourceHidden(t *testing.T) {
	s := openStore(t)
	seed(t, s)
	ctx := context.Background()
	require.NoError(t, s.SetSourceEnabled(ctx, "b", false))

	page, err := s.Search(ctx, Query{})
	require.NoError(t, err)
	assert.Equal(t, []string{"a2", "a1"}, ids(page))

	f, err := s.Facets(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, 2, f.Total)
	assert.ErrorIs(t, s.SetSourceEnabled(ctx, "nope", true), ErrNotFound)
}

func TestFacets(t *testing.T) {
	s := openStore(t)
	seed(t, s)
	ctx := context.Background()

	f, err := s.Facets(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, 3, f.Total)
	assert.Equal(t, []Facet{
		{Value: "eng", Label: "English", Count: 2},
		{Value: "spa", Label: "Spanish", Count: 2},
	}, f.Languages)
	assert.Equal(t, []Facet{
		{Value: "1080p", Label: "1080p", Count: 1},
		{Value: "720p", Label: "720p", Count: 1},
		{Value: "Unknown", Label: "Unknown", Count: 1},
	}, f.Qualities)
	assert.Equal(t, []Facet{
		{Value: "ES", Label: "Spain", Count: 1},
		{Value: "US", Label: "United States", Count: 2},
	}, f.Countries)
	assert.Equal(t, 1, f.Adult)

	all, err := s.Facets(ctx, true)
	require.NoError(t, err)
	assert.Equal(t, 4, all.Total)
	assert.Equal(t, 1, all.Adult)
	assert.Contains(t, all.Languages, Facet{Value: LanguageNone, Label: "Unknown", Count: 1})

	// A probe changes the cached counts.
	require.NoError(t, s.SetProbe(ctx, "b1", ProbeResult{Status: StatusOnline, Height: 2160, CheckedAt: time.Now()}))
	f, err = s.Facets(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, "4K", f.Qualities[0].Value)
	assert.Contains(t, f.Statuses, Facet{Value: StatusOnline, Label: StatusOnline, Count: 1})
}

func TestProbeSurvivesRefresh(t *testing.T) {
	s := openStore(t)
	seed(t, s)
	ctx := context.Background()

	require.NoError(t, s.SetProbe(ctx, "b1", ProbeResult{Status: StatusOnline, Height: 1080, Codecs: "avc1", LatencyMS: 42, CheckedAt: time.Now()}))
	page, err := s.Search(ctx, Query{Text: "fhd", Sources: []string{"b"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"b1"}, ids(page), "probed quality is searchable")

	// Refreshing the source keeps the probe and drops missing channels.
	require.NoError(t, s.ReplaceSource(ctx, srcB, []Channel{{ID: "b1", Name: "Cartoon Classics", URL: "http://s/cc2"}}))
	got, err := s.Channels(ctx, []string{"b1"})
	require.NoError(t, err)
	c := got["b1"]
	assert.Equal(t, StatusOnline, c.Status)
	assert.Equal(t, "1080p", c.Quality)
	assert.Equal(t, 1080, c.Height)
	assert.Equal(t, "http://s/cc2", c.URL)
	require.NotNil(t, c.CheckedAt)

	require.NoError(t, s.ReplaceSource(ctx, srcB, nil))
	got, err = s.Channels(ctx, []string{"b1"})
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestLineup(t *testing.T) {
	s := openStore(t)
	seed(t, s)
	ctx := context.Background()

	n, err := s.AddToLineup(ctx, []string{"a1", "b1", "a2", "a1", "missing"})
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	require.NoError(t, s.UpdateLineupEntry(ctx, "b1", Override{Number: 10, Name: "Toons", GuideURL: "http://g/x.xml", GuideChannelID: "toons", Transcode: TranscodeAlways}))
	assert.ErrorIs(t, s.UpdateLineupEntry(ctx, "zzz", Override{}), ErrNotFound)
	require.Error(t, s.UpdateLineupEntry(ctx, "b1", Override{Number: -1}))
	require.Error(t, s.UpdateLineupEntry(ctx, "b1", Override{Transcode: "sometimes"}))

	entries, err := s.Lineup(ctx, 1)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	assert.Equal(t, []int{1, 10, 11}, []int{entries[0].Number, entries[1].Number, entries[2].Number})
	assert.Equal(t, "Toons", entries[1].Name())
	assert.Equal(t, "animation", entries[1].Group())
	assert.Equal(t, "toons", entries[1].GuideRefs()[0].ChannelID)
	assert.Equal(t, TranscodeAlways, entries[1].Override.Transcode)
	assert.Equal(t, TranscodeDefault, entries[0].Override.Transcode)
	assert.Equal(t, "News", entries[0].Group())

	page, err := s.Search(ctx, Query{InLineup: "no"})
	require.NoError(t, err)
	assert.Empty(t, page.Items)
	page, err = s.Search(ctx, Query{Text: "cnn"})
	require.NoError(t, err)
	assert.True(t, page.Items[0].InLineup)

	require.NoError(t, s.ReorderLineup(ctx, []string{"a2", "unknown"}))
	entries, err = s.Lineup(ctx, 100)
	require.NoError(t, err)
	assert.Equal(t, "a2", entries[0].Channel.ID)
	assert.Equal(t, "a1", entries[1].Channel.ID)
	assert.Equal(t, 100, entries[0].Number)

	// A channel its source dropped stays in the lineup from its snapshot.
	require.NoError(t, s.ReplaceSource(ctx, srcA, []Channel{{ID: "a2", Name: "Canal 24 Horas", URL: "http://s/24h"}}))
	entries, err = s.Lineup(ctx, 1)
	require.NoError(t, err)
	assert.True(t, entries[1].Missing)
	assert.Equal(t, "CNN International", entries[1].Channel.Name)
	assert.Equal(t, "http://s/cnn", entries[1].Channel.URL)

	require.NoError(t, s.RemoveFromLineup(ctx, []string{"a1", "b1"}))
	entries, err = s.Lineup(ctx, 1)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestSourcesAndSettings(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	require.NoError(t, s.SyncBuiltins(ctx, []Source{srcA, srcB}))
	require.NoError(t, s.SetSourceEnabled(ctx, "a", false))
	require.NoError(t, s.AddSource(ctx, Source{ID: "mine", Name: "Mine", Kind: KindM3U, URL: "http://m", Enabled: true}))

	// Re-syncing keeps the user's enabled flag and drops retired built-ins.
	require.NoError(t, s.SyncBuiltins(ctx, []Source{srcA}))
	all, err := s.Sources(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, "a", all[0].ID)
	assert.False(t, all[0].Enabled)
	assert.Equal(t, "mine", all[1].ID)

	require.NoError(t, s.RecordSourceError(ctx, "a", "boom"))
	a, err := s.Source(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, "boom", a.LastError)

	assert.ErrorIs(t, s.DeleteSource(ctx, "a"), ErrBuiltin)
	assert.ErrorIs(t, s.DeleteSource(ctx, "nope"), ErrNotFound)
	require.NoError(t, s.DeleteSource(ctx, "mine"))

	v, err := s.Setting(ctx, "k", "def")
	require.NoError(t, err)
	assert.Equal(t, "def", v)
	require.NoError(t, s.SetSetting(ctx, "k", "v1"))
	require.NoError(t, s.SetSetting(ctx, "k", "v2"))
	v, err = s.Setting(ctx, "k", "def")
	require.NoError(t, err)
	assert.Equal(t, "v2", v)
}

func TestQualityBucket(t *testing.T) {
	assert.Equal(t, "4K", QualityBucket(2160))
	assert.Equal(t, "1080p", QualityBucket(1080))
	assert.Equal(t, "720p", QualityBucket(720))
	assert.Equal(t, "SD", QualityBucket(576))
	assert.Equal(t, "Unknown", QualityBucket(0))
}
