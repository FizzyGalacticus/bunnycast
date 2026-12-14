package xmltv

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const guide = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE tv SYSTEM "xmltv.dtd">
<tv generator-info-name="test">
  <channel id="cnn.us"><display-name lang="en">CNN</display-name><display-name>CNN US</display-name><icon src="http://i/cnn.png"/></channel>
  <channel id="bbc.uk"><display-name>BBC One</display-name></channel>
  <programme start="20261214100000 +0000" stop="20261214110000 +0000" channel="cnn.us">
    <title lang="en">Old News &amp; Weather</title>
  </programme>
  <programme start="20261214120000 +0000" stop="20261214130000 +0000" channel="cnn.us">
    <title lang="en">Newsroom</title><desc>Live&nbsp;coverage</desc>
    <category>News</category><!-- comment -->
  </programme>
  <programme start="20261214120000 +0000" stop="20261214130000 +0000" channel="bbc.uk">
    <title>EastEnders</title>
  </programme>
  <programme start="20261214120000 +0000" stop="20261214130000 +0000" channel="nochannel">
    <title>Orphan</title>
  </programme>
</tv>`

func TestFilterRun(t *testing.T) {
	var matched []Channel
	f := Filter{
		Match: func(ch Channel) []string {
			matched = append(matched, ch)
			switch ch.ID {
			case "cnn.us":
				return []string{"out-1", "out-2"}
			case "nochannel":
				return []string{"out-3"}
			}
			return nil
		},
		Since: time.Date(2026, 12, 14, 11, 30, 0, 0, time.UTC),
	}

	var body bytes.Buffer
	counts, err := f.Run(strings.NewReader(guide), &body)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"out-1": 1, "out-2": 1, "out-3": 1}, counts)

	require.Len(t, matched, 3)
	assert.Equal(t, Channel{ID: "cnn.us", Names: []string{"CNN", "CNN US"}, Icon: "http://i/cnn.png"}, matched[0])
	assert.Equal(t, Channel{ID: "nochannel"}, matched[2])

	out := body.String()
	assert.NotContains(t, out, "Old News", "programmes that ended before Since are dropped")
	assert.NotContains(t, out, "EastEnders")
	assert.NotContains(t, out, "comment")
	assert.Contains(t, out, `channel="out-1"`)
	assert.Contains(t, out, `channel="out-2"`)
	assert.Contains(t, out, "Live coverage", "HTML entities are decoded and re-encoded as text")
}

func TestFilterBadXML(t *testing.T) {
	f := Filter{Match: func(Channel) []string { return []string{"x"} }}
	_, err := f.Run(strings.NewReader(`<tv><programme channel="a"><title>`), io.Discard)
	require.Error(t, err)
}

func TestLatin1(t *testing.T) {
	doc := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><tv><channel id=\"a\"><display-name>Caf\xe9</display-name></channel></tv>"
	var got Channel
	f := Filter{Match: func(ch Channel) []string { got = ch; return nil }}
	_, err := f.Run(strings.NewReader(doc), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, []string{"Café"}, got.Names)
}

func TestWriterProducesValidDocument(t *testing.T) {
	var body bytes.Buffer
	f := Filter{Match: func(ch Channel) []string {
		if ch.ID == "cnn.us" {
			return []string{"mine"}
		}
		return nil
	}}
	_, err := f.Run(strings.NewReader(guide), &body)
	require.NoError(t, err)

	var doc bytes.Buffer
	w := NewWriter(&doc, "bunnycast")
	w.Channel(OutChannel{ID: "mine", Names: []string{"My <CNN>", ""}, Icon: "http://i/x.png?a=1&b=2"})
	w.Programmes(&body)
	require.NoError(t, w.Close())

	var parsed struct {
		Channels []struct {
			ID    string   `xml:"id,attr"`
			Names []string `xml:"display-name"`
		} `xml:"channel"`
		Programmes []struct {
			Channel string `xml:"channel,attr"`
			Title   string `xml:"title"`
		} `xml:"programme"`
	}
	require.NoError(t, xml.Unmarshal(doc.Bytes(), &parsed))
	require.Len(t, parsed.Channels, 1)
	assert.Equal(t, []string{"My <CNN>"}, parsed.Channels[0].Names)
	require.Len(t, parsed.Programmes, 2)
	assert.Equal(t, "mine", parsed.Programmes[0].Channel)
	assert.Equal(t, "Old News & Weather", parsed.Programmes[0].Title)
}

func TestParseTime(t *testing.T) {
	got, ok := ParseTime("20261214120000 +0100")
	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC), got.UTC())

	got, ok = ParseTime("20261214120000")
	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC), got)

	_, ok = ParseTime("tomorrow")
	assert.False(t, ok)
}
