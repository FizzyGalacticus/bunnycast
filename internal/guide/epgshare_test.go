package guide

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
)

const epgIndex = `<a href="epg_ripper_US2.xml.gz">epg_ripper_US2.xml.gz</a>
<a href="epg_ripper_US_LOCALS1.xml.gz">x</a> <a href="epg_ripper_UK1.xml.gz">x</a>
<a href="epg_ripper_USA_FAKE.xml.gz">x</a> <a href="epg_ripper_ALL_SOURCES1.xml.gz">x</a>
<a href="epg_ripper_US_SPORTS1.xml.gz">x</a>`

func TestEPGShareFiles(t *testing.T) {
	b := "https://e/"
	assert.Equal(t, []string{b + "epg_ripper_US2.xml.gz", b + "epg_ripper_US_LOCALS1.xml.gz", b + "epg_ripper_US_SPORTS1.xml.gz"},
		epgShareFiles(b, epgIndex, "US"), "national guide first; USA_FAKE is not the US")
	assert.Equal(t, []string{b + "epg_ripper_UK1.xml.gz"}, epgShareFiles(b, epgIndex, "UK"))
	assert.Empty(t, epgShareFiles(b, epgIndex, "FR"))
}

func TestKeys(t *testing.T) {
	assert.Equal(t, []string{"kvvufox5lasvegasnv", "call:kvvu"}, targetKeys(Target{Name: "KVVU FOX 5 Las Vegas NV", Country: "US"}))
	assert.Equal(t, []string{"fox5kvvulasvegas", "call:kvvu"}, targetKeys(Target{Name: "Fox 5 KVVU Las Vegas"}))
	assert.Equal(t, []string{"kidswild"}, targetKeys(Target{Name: "Kids Wild", Country: "US"}), "only upper-case call signs")
	assert.Equal(t, []string{"kvvufox5"}, targetKeys(Target{Name: "KVVU FOX 5", Country: "UK"}), "call signs are American")

	assert.Equal(t, []string{"kvvudt", "call:kvvu"}, guideKeys("KVVU-DT"))
	assert.Equal(t, []string{"kvvudt2"}, guideKeys("KVVU-DT2"), "subchannels are not the station")
	assert.Equal(t, []string{"comedycentral"}, guideKeys("Comedy Central HD"))
}

func TestBuildFallback(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	files := map[string]string{
		"/epg/": epgIndex,
		"/epg/epg_ripper_US2.xml.gz": `<tv><channel id="Comedy.Central.HD.us2"><display-name>Comedy Central HD</display-name></channel>` +
			programme("Comedy.Central.HD.us2", "South Park") + `</tv>`,
		"/epg/epg_ripper_US_LOCALS1.xml.gz": `<tv><channel id="KVVU-DT2.l"><display-name>KVVU-DT2</display-name></channel>
			<channel id="KVVU-DT.l"><display-name>KVVU-DT</display-name></channel>` +
			programme("KVVU-DT2.l", "Subchannel") + programme("KVVU-DT.l", "FOX 5 News") + `</tv>`,
		"/epg/epg_ripper_US_SPORTS1.xml.gz": `<tv></tv>`,
		"/epg/epg_ripper_UK1.xml.gz":        `<tv></tv>`,
		"/own.xml":                          `<tv><channel id="cnn"><display-name>CNN</display-name></channel>` + programme("cnn", "Newsroom") + `</tv>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		doc, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(doc))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cache, err := fetch.New(filepath.Join(dir, "cache"))
	require.NoError(t, err)
	b := NewBuilder(cache, WithFallback(NewEPGShare(cache, srv.URL+"/epg", slog.New(slog.DiscardHandler))))
	b.now = func() time.Time { return time.Date(2026, 12, 14, 12, 30, 0, 0, time.UTC) }

	build := func(targets ...Target) Result {
		res, err := b.Build(context.Background(), targets, nil, filepath.Join(dir, "guide.xml.gz"))
		require.NoError(t, err)
		return res
	}

	// Everything covered by its own guide: epgshare01 is never asked.
	own := Target{OutID: "cnn", Name: "CNN", Country: "US", Refs: refs(srv.URL+"/own.xml", "cnn")}
	build(own)
	assert.Zero(t, hits["/epg/"])

	res := build(own,
		Target{OutID: "cc", Name: "Comedy Central", Country: "US"},
		Target{OutID: "fox5", Name: "Fox 5 KVVU Las Vegas", Country: "US"},
	)
	assert.Equal(t, Match{URL: srv.URL + "/epg/epg_ripper_US2.xml.gz", ChannelID: "Comedy.Central.HD.us2", ByName: true, Programmes: 1}, res.Matches["cc"])
	assert.Equal(t, Match{URL: srv.URL + "/epg/epg_ripper_US_LOCALS1.xml.gz", ChannelID: "KVVU-DT.l", ByName: true, Programmes: 1}, res.Matches["fox5"],
		"matched by call sign, to the main feed")
	assert.Equal(t, "/own.xml", res.Matches["cnn"].URL[len(srv.URL):], "a channel's own guide wins")
	assert.Zero(t, hits["/epg/epg_ripper_US_SPORTS1.xml.gz"], "reading stops once the country's channels are matched")
	assert.Zero(t, hits["/epg/epg_ripper_UK1.xml.gz"], "only the lineup's countries are read")
}

func refs(url, id string) []catalog.GuideRef {
	return []catalog.GuideRef{{URL: url, ChannelID: id}}
}
