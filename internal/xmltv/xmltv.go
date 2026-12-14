// Package xmltv streams XMLTV guides: it filters and renames the programmes
// of the channels a caller wants without holding a whole guide in memory,
// and writes a combined guide.
package xmltv

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Channel identifies a source guide channel.
type Channel struct {
	ID    string
	Names []string
	Icon  string
}

// Filter copies the programmes of matched channels from one guide.
type Filter struct {
	// Match returns the output channel IDs that take the programmes of a
	// source channel, or nil to drop them. It is called once per source
	// channel: at its <channel> element, or at its first programme when the
	// guide has no such element (Names is then empty).
	Match func(Channel) []string
	// Since drops programmes that end before it. The zero value keeps all.
	Since time.Time
}

// Run reads the guide from r and writes each kept <programme> to w, once per
// output channel, with its channel attribute replaced. It returns how many
// programmes each output channel received.
func (f Filter) Run(r io.Reader, w io.Writer) (map[string]int, error) {
	dec := newDecoder(r)
	enc := xml.NewEncoder(w)
	counts := map[string]int{}
	mapping := map[string][]string{}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return counts, fmt.Errorf("xmltv: %w", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "tv":
			// Descend into the root.
		case "channel":
			var el channelElem
			if err := dec.DecodeElement(&el, &start); err != nil {
				return counts, fmt.Errorf("xmltv: channel: %w", err)
			}
			if _, seen := mapping[el.ID]; !seen {
				mapping[el.ID] = f.Match(el.channel())
			}
		case "programme":
			if err := f.programme(dec, enc, start, mapping, counts); err != nil {
				return counts, err
			}
		default:
			if err := dec.Skip(); err != nil {
				return counts, fmt.Errorf("xmltv: %w", err)
			}
		}
	}
	if err := enc.Flush(); err != nil {
		return counts, err
	}
	return counts, nil
}

func (f Filter) programme(dec *xml.Decoder, enc *xml.Encoder, start xml.StartElement, mapping map[string][]string, counts map[string]int) error {
	id := attr(start, "channel")
	outs, seen := mapping[id]
	if !seen {
		outs = f.Match(Channel{ID: id})
		mapping[id] = outs
	}
	if len(outs) == 0 || f.ended(start) {
		return dec.Skip()
	}

	toks, err := collect(dec, start)
	if err != nil {
		return fmt.Errorf("xmltv: programme: %w", err)
	}
	for _, out := range outs {
		toks[0] = withAttr(start, "channel", out)
		for _, t := range toks {
			if err := enc.EncodeToken(t); err != nil {
				return fmt.Errorf("xmltv: write: %w", err)
			}
		}
		counts[out]++
	}
	return nil
}

func (f Filter) ended(start xml.StartElement) bool {
	if f.Since.IsZero() {
		return false
	}
	stop, ok := ParseTime(attr(start, "stop"))
	return ok && stop.Before(f.Since)
}

// collect gathers start and every token up to its matching end element.
func collect(dec *xml.Decoder, start xml.StartElement) ([]xml.Token, error) {
	toks := []xml.Token{start.Copy()}
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			toks = append(toks, t.Copy())
		case xml.EndElement:
			depth--
			toks = append(toks, t)
		case xml.CharData:
			toks = append(toks, t.Copy())
		}
		// Comments, directives and processing instructions are dropped.
	}
	return toks, nil
}

type channelElem struct {
	ID    string   `xml:"id,attr"`
	Names []string `xml:"display-name"`
	Icons []struct {
		Src string `xml:"src,attr"`
	} `xml:"icon"`
}

func (c channelElem) channel() Channel {
	ch := Channel{ID: c.ID}
	for _, n := range c.Names {
		if n = strings.TrimSpace(n); n != "" {
			ch.Names = append(ch.Names, n)
		}
	}
	if len(c.Icons) > 0 {
		ch.Icon = c.Icons[0].Src
	}
	return ch
}

func attr(el xml.StartElement, name string) string {
	for _, a := range el.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func withAttr(el xml.StartElement, name, value string) xml.StartElement {
	out := el.Copy()
	for i, a := range out.Attr {
		if a.Name.Local == name {
			out.Attr[i].Value = value
			return out
		}
	}
	out.Attr = append(out.Attr, xml.Attr{Name: xml.Name{Local: name}, Value: value})
	return out
}

// ParseTime reads an XMLTV timestamp such as "20261214120000 +0000". A
// missing zone means UTC.
func ParseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"20060102150405 -0700", "20060102150405"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func newDecoder(r io.Reader) *xml.Decoder {
	dec := xml.NewDecoder(r)
	// Many grabbers emit HTML entities such as &nbsp; in descriptions.
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = charsetReader
	return dec
}

// charsetReader handles the non-UTF-8 encodings seen in the wild. Windows-1252
// is read as Latin-1, which differs only in a few punctuation marks.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
		return &latin1Reader{r: input}, nil
	}
	return nil, fmt.Errorf("unsupported charset %q", charset)
}

type latin1Reader struct {
	r   io.Reader
	buf []byte
}

func (l *latin1Reader) Read(p []byte) (int, error) {
	// Each Latin-1 byte becomes at most two UTF-8 bytes.
	n := len(p) / 2
	if n == 0 {
		n = 1
	}
	if cap(l.buf) < n {
		l.buf = make([]byte, n)
	}
	m, err := l.r.Read(l.buf[:n])
	out := p[:0]
	for _, b := range l.buf[:m] {
		out = append(out, string(rune(b))...)
	}
	if len(out) > len(p) {
		// Only reachable when len(p) is 1 and the byte is non-ASCII.
		return 0, io.ErrShortBuffer
	}
	return len(out), err
}
