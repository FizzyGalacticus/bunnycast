// Package m3u reads and writes extended M3U playlists as used by IPTV
// players: #EXTM3U headers with guide URLs, #EXTINF lines with tvg-*
// attributes, and #EXTVLCOPT / #EXTGRP hints.
package m3u

import (
	"bufio"
	"io"
	"strings"
)

// maxLine bounds a single playlist line; some generated playlists put dozens
// of guide URLs on the header line.
const maxLine = 1 << 20

// Playlist is a parsed M3U file.
type Playlist struct {
	// Attrs are the #EXTM3U header attributes, keys lowercased.
	Attrs map[string]string
	// Entries are the playlist items in file order.
	Entries []Entry
}

// Entry is one playlist item.
type Entry struct {
	// Attrs are the #EXTINF attributes, keys lowercased.
	Attrs map[string]string
	// Title is the display text after the #EXTINF comma.
	Title string
	// URL is the stream location.
	URL string
	// Group is set from #EXTGRP when group-title is absent.
	Group string
	// Referrer and UserAgent come from #EXTVLCOPT lines or the
	// http-referrer / http-user-agent attributes.
	Referrer  string
	UserAgent string
}

// Attr returns the first non-empty attribute among keys.
func (e Entry) Attr(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(e.Attrs[k]); v != "" {
			return v
		}
	}
	return ""
}

// GroupTitle returns group-title, falling back to #EXTGRP.
func (e Entry) GroupTitle() string {
	if g := e.Attr("group-title"); g != "" {
		return g
	}
	return e.Group
}

// GuideURLs returns the XMLTV URLs the header advertises. Players disagree
// on the attribute name, and several URLs may be comma separated.
func (p *Playlist) GuideURLs() []string {
	var urls []string
	seen := map[string]bool{}
	for _, key := range []string{"x-tvg-url", "url-tvg", "tvg-url"} {
		for u := range strings.SplitSeq(p.Attrs[key], ",") {
			u = strings.TrimSpace(u)
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return urls
}

// Parse reads a playlist. It is lenient: unknown directives are skipped and
// a missing #EXTM3U header is tolerated, since many hand-edited lists omit it.
func Parse(r io.Reader) (*Playlist, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLine)

	p := &Playlist{Attrs: map[string]string{}}
	var cur *Entry
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		switch {
		case line == "":
		case hasPrefixFold(line, "#EXTM3U"):
			attrs, _ := parseAttrs(line[len("#EXTM3U"):])
			for k, v := range attrs {
				p.Attrs[k] = v
			}
		case hasPrefixFold(line, "#EXTINF:"):
			cur = parseExtinf(line[len("#EXTINF:"):])
		case hasPrefixFold(line, "#EXTVLCOPT:"):
			if cur != nil {
				applyVLCOpt(cur, line[len("#EXTVLCOPT:"):])
			}
		case hasPrefixFold(line, "#EXTGRP:"):
			if cur != nil {
				cur.Group = strings.TrimSpace(line[len("#EXTGRP:"):])
			}
		case strings.HasPrefix(line, "#"):
			// Other directives (#KODIPROP, #EXT-X-*, comments) are ignored.
		default:
			if cur == nil {
				// A bare URL with no #EXTINF still names a stream.
				cur = &Entry{Attrs: map[string]string{}}
			}
			cur.URL = line
			p.Entries = append(p.Entries, *cur)
			cur = nil
		}
	}
	return p, sc.Err()
}

func parseExtinf(s string) *Entry {
	// Skip the duration, which runs up to the first space or comma.
	i := strings.IndexAny(s, " \t,")
	if i < 0 {
		return &Entry{Attrs: map[string]string{}}
	}
	attrs, title := parseAttrs(s[i:])
	e := &Entry{Attrs: attrs, Title: strings.TrimSpace(title)}
	e.Referrer = e.Attr("http-referrer", "http-referer")
	e.UserAgent = e.Attr("http-user-agent", "user-agent")
	return e
}

func applyVLCOpt(e *Entry, opt string) {
	key, value, ok := strings.Cut(opt, "=")
	if !ok {
		return
	}
	value = strings.TrimSpace(value)
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "http-referrer", "http-referer":
		e.Referrer = value
	case "http-user-agent":
		e.UserAgent = value
	}
}

// parseAttrs reads key="value" pairs until an unquoted comma, returning the
// attributes and whatever follows the comma.
func parseAttrs(s string) (map[string]string, string) {
	attrs := map[string]string{}
	i := 0
	for i < len(s) {
		switch s[i] {
		case ' ', '\t':
			i++
			continue
		case ',':
			return attrs, s[i+1:]
		}
		eq := strings.IndexAny(s[i:], "=, \t")
		if eq < 0 {
			return attrs, ""
		}
		if s[i+eq] != '=' {
			// A bare word with no value, e.g. a stray flag: skip it.
			i += eq
			continue
		}
		key := strings.ToLower(s[i : i+eq])
		i += eq + 1
		var value string
		value, i = readValue(s, i)
		attrs[key] = value
	}
	return attrs, ""
}

func readValue(s string, i int) (string, int) {
	if i >= len(s) {
		return "", i
	}
	if q := s[i]; q == '"' || q == '\'' {
		end := strings.IndexByte(s[i+1:], q)
		if end < 0 {
			return s[i+1:], len(s)
		}
		return s[i+1 : i+1+end], i + end + 2
	}
	end := strings.IndexAny(s[i:], " \t,")
	if end < 0 {
		return s[i:], len(s)
	}
	return s[i : i+end], i + end
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}
