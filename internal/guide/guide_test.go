package guide

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"io"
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

func programme(channel, title string) string {
	return `<programme start="20261214120000 +0000" stop="20261214130000 +0000" channel="` + channel + `"><title>` + title + `</title></programme>`
}

var guides = map[string]string{
	"/playlist.xml": `<tv><channel id="fast-1"><display-name>Fast One</display-name></channel>
		<channel id="fast-2"><display-name>Fast Two</display-name></channel>` +
		programme("fast-1", "Fast Show") + `<programme start="20200101000000 +0000" stop="20200101010000 +0000" channel="fast-2"><title>Ancient</title></programme></tv>`,
	"/country.xml.gz": `<tv><channel id="CNN.us"><display-name>CNN</display-name></channel>
		<channel id="BBCOne.uk"><display-name>BBC One</display-name></channel>` +
		programme("CNN.us", "Newsroom") + programme("BBCOne.uk", "EastEnders") + `</tv>`,
	"/extra.xml": `<tv><channel id="x1"><display-name>Extra Channel</display-name></channel>` + programme("x1", "Extra Show") + `</tv>`,
}

func guideServer(t *testing.T) (*httptest.Server, map[string]int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		doc, ok := guides[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if filepath.Ext(r.URL.Path) == ".gz" {
			gz := gzip.NewWriter(w)
			_, _ = gz.Write([]byte(doc))
			_ = gz.Close()
			return
		}
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

type parsedGuide struct {
	Channels []struct {
		ID    string   `xml:"id,attr"`
		Names []string `xml:"display-name"`
	} `xml:"channel"`
	Programmes []struct {
		Channel string `xml:"channel,attr"`
		Title   string `xml:"title"`
	} `xml:"programme"`
}

func TestBuild(t *testing.T) {
	srv, hits := guideServer(t)
	dir := t.TempDir()
	cache, err := fetch.New(filepath.Join(dir, "cache"))
	require.NoError(t, err)
	b := NewBuilder(cache, WithGenerator("test"))
	b.now = func() time.Time { return time.Date(2026, 12, 14, 12, 30, 0, 0, time.UTC) }

	ref := func(path, id string) catalog.GuideRef { return catalog.GuideRef{URL: srv.URL + path, ChannelID: id} }
	targets := []Target{
		{OutID: "t1", Name: "Fast One", Number: 1, Logo: "http://logo/1.png", Refs: []catalog.GuideRef{ref("/playlist.xml", "fast-1")}},
		{OutID: "t2", Name: "CNN", Number: 2, Refs: []catalog.GuideRef{ref("/playlist.xml", "fast-2"), ref("/country.xml.gz", "CNN.us")}},
		{OutID: "t3", Name: "BBC One HD", Number: 3, Refs: []catalog.GuideRef{ref("/missing.xml", "x"), ref("/country.xml.gz", "nope")}},
		{OutID: "t4", Name: "Nothing", Number: 4},
		{OutID: "t5", Name: "Fast One copy", Number: 5, Refs: []catalog.GuideRef{ref("/playlist.xml", "fast-1")}},
		{OutID: "t6", Name: "Extra Channel", Number: 6},
	}
	dest := filepath.Join(dir, "guide.xml.gz")
	res, err := b.Build(context.Background(), targets, []string{srv.URL + "/extra.xml"}, dest)
	require.NoError(t, err)

	assert.Equal(t, 6, res.Channels)
	assert.Equal(t, 5, res.Matched)
	assert.Equal(t, 5, res.Programmes)
	assert.Equal(t, Match{URL: srv.URL + "/playlist.xml", ChannelID: "fast-1", Programmes: 1}, res.Matches["t1"])
	assert.Equal(t, Match{URL: srv.URL + "/country.xml.gz", ChannelID: "CNN.us", Programmes: 1}, res.Matches["t2"],
		"the second reference is used when the first has no current programmes")
	assert.Equal(t, Match{URL: srv.URL + "/country.xml.gz", ChannelID: "BBCOne.uk", ByName: true, Programmes: 1}, res.Matches["t3"])
	assert.Equal(t, Match{URL: srv.URL + "/extra.xml", ChannelID: "x1", ByName: true, Programmes: 1}, res.Matches["t6"])
	assert.NotContains(t, res.Matches, "t4")
	assert.Contains(t, res.Errors, srv.URL+"/missing.xml")
	assert.Equal(t, 1, hits["/country.xml.gz"], "guides are downloaded once per build")

	rc, err := Open(dest)
	require.NoError(t, err)
	doc, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())

	var g parsedGuide
	require.NoError(t, xml.Unmarshal(doc, &g))
	require.Len(t, g.Channels, 6)
	assert.Equal(t, []string{"Fast One", "1"}, g.Channels[0].Names)
	got := map[string]string{}
	for _, p := range g.Programmes {
		got[p.Channel] = p.Title
	}
	assert.Equal(t, map[string]string{
		"t1": "Fast Show", "t2": "Newsroom", "t3": "EastEnders", "t5": "Fast Show", "t6": "Extra Show",
	}, got)
	assert.False(t, bytes.Contains(doc, []byte("Ancient")))
}

func TestBuildEmpty(t *testing.T) {
	dir := t.TempDir()
	cache, err := fetch.New(dir)
	require.NoError(t, err)
	dest := filepath.Join(dir, "guide.xml.gz")
	res, err := NewBuilder(cache).Build(context.Background(), nil, nil, dest)
	require.NoError(t, err)
	assert.Zero(t, res.Matched)

	rc, err := Open(dest)
	require.NoError(t, err)
	defer func() { _ = rc.Close() }()
	var g parsedGuide
	require.NoError(t, xml.NewDecoder(rc).Decode(&g))
	assert.Empty(t, g.Channels)
}
