package m3u

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sample = "\ufeff#EXTM3U x-tvg-url=\"https://a.example/guide.xml.gz, https://b.example/g.xml\" url-tvg=\"https://a.example/guide.xml.gz\"\n" +
	`#EXTINF:-1 tvg-id="CNN.us@East" tvg-name="CNN" tvg-logo="https://logo/cnn.png" group-title="News;Top",CNN, East (1080p)
#EXTVLCOPT:http-referrer=https://ref.example/
#EXTVLCOPT:http-user-agent=Mozilla/5.0 (X11)
https://stream.example/cnn.m3u8

#EXTINF:0,Bare Title
#EXTGRP:Music
http://stream.example/music.ts
#KODIPROP:inputstream=adaptive
#EXTINF:-1 tvg-id=Unquoted http-user-agent="UA 1" tvg-chno='12',Inline UA
https://stream.example/ua.m3u8
https://stream.example/no-extinf.m3u8
`

func TestParse(t *testing.T) {
	p, err := Parse(strings.NewReader(sample))
	require.NoError(t, err)

	assert.Equal(t, []string{"https://a.example/guide.xml.gz", "https://b.example/g.xml"}, p.GuideURLs())
	require.Len(t, p.Entries, 4)

	cnn := p.Entries[0]
	assert.Equal(t, "CNN, East (1080p)", cnn.Title)
	assert.Equal(t, "CNN.us@East", cnn.Attr("tvg-id"))
	assert.Equal(t, "News;Top", cnn.GroupTitle())
	assert.Equal(t, "https://ref.example/", cnn.Referrer)
	assert.Equal(t, "Mozilla/5.0 (X11)", cnn.UserAgent)
	assert.Equal(t, "https://stream.example/cnn.m3u8", cnn.URL)

	bare := p.Entries[1]
	assert.Equal(t, "Bare Title", bare.Title)
	assert.Equal(t, "Music", bare.GroupTitle())

	inline := p.Entries[2]
	assert.Equal(t, "Unquoted", inline.Attr("tvg-id"))
	assert.Equal(t, "12", inline.Attr("tvg-chno"))
	assert.Equal(t, "UA 1", inline.UserAgent)
	assert.Equal(t, "Inline UA", inline.Title)

	assert.Equal(t, "https://stream.example/no-extinf.m3u8", p.Entries[3].URL)
}

func TestParseEmpty(t *testing.T) {
	p, err := Parse(strings.NewReader(""))
	require.NoError(t, err)
	assert.Empty(t, p.Entries)
	assert.Empty(t, p.GuideURLs())
}

func TestAttrFallback(t *testing.T) {
	e := Entry{Attrs: map[string]string{"tvg-name": " ", "tvg-id": "x"}}
	assert.Equal(t, "x", e.Attr("tvg-name", "tvg-id"))
	assert.Empty(t, e.Attr("missing"))
}

func TestWriteRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, Attr{"x-tvg-url", "http://h/guide.xml"}, Attr{"empty", ""})
	w.Write(Item{
		Attrs:     []Attr{{"tvg-id", "a1"}, {"tvg-name", `Say "Hi"`}, {"group-title", "News"}, {"tvg-logo", ""}},
		Title:     "Line\nBreak",
		URL:       "http://s/1.m3u8",
		Referrer:  "http://ref/",
		UserAgent: "UA",
	})
	require.NoError(t, w.Close())

	want := "#EXTM3U x-tvg-url=\"http://h/guide.xml\"\n" +
		"#EXTINF:-1 tvg-id=\"a1\" tvg-name=\"Say 'Hi'\" group-title=\"News\",Line Break\n" +
		"#EXTVLCOPT:http-referrer=http://ref/\n" +
		"#EXTVLCOPT:http-user-agent=UA\n" +
		"http://s/1.m3u8\n"
	assert.Equal(t, want, buf.String())

	p, err := Parse(&buf)
	require.NoError(t, err)
	require.Len(t, p.Entries, 1)
	assert.Equal(t, "Say 'Hi'", p.Entries[0].Attr("tvg-name"))
	assert.Equal(t, "UA", p.Entries[0].UserAgent)
}
