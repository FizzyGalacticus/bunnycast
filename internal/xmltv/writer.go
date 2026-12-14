package xmltv

import (
	"bufio"
	"encoding/xml"
	"io"
)

// OutChannel is a <channel> element to write.
type OutChannel struct {
	ID string
	// Names become display-name elements; players show the first.
	Names []string
	Icon  string
	URL   string
}

// Writer emits a combined XMLTV document: the header, every channel, then
// the programme bodies, then the closing tag.
type Writer struct {
	bw  *bufio.Writer
	enc *xml.Encoder
	err error
}

// NewWriter writes the XML declaration and opens the <tv> root.
func NewWriter(w io.Writer, generator string) *Writer {
	bw := bufio.NewWriter(w)
	xw := &Writer{bw: bw, enc: xml.NewEncoder(bw)}
	xw.writeString(xml.Header + "<!DOCTYPE tv SYSTEM \"xmltv.dtd\">\n")
	xw.encode(xml.StartElement{
		Name: xml.Name{Local: "tv"},
		Attr: []xml.Attr{{Name: xml.Name{Local: "generator-info-name"}, Value: generator}},
	})
	return xw
}

// Channel writes one <channel> element.
func (xw *Writer) Channel(ch OutChannel) {
	start := xml.StartElement{
		Name: xml.Name{Local: "channel"},
		Attr: []xml.Attr{{Name: xml.Name{Local: "id"}, Value: ch.ID}},
	}
	xw.encode(start)
	for _, n := range ch.Names {
		if n == "" {
			continue
		}
		xw.element("display-name", nil, n)
	}
	if ch.Icon != "" {
		xw.element("icon", []xml.Attr{{Name: xml.Name{Local: "src"}, Value: ch.Icon}}, "")
	}
	if ch.URL != "" {
		xw.element("url", nil, ch.URL)
	}
	xw.encode(start.End())
}

// Programmes copies already encoded <programme> elements, as written by
// Filter.Run, into the document.
func (xw *Writer) Programmes(r io.Reader) {
	xw.flushEncoder()
	if xw.err != nil {
		return
	}
	_, xw.err = io.Copy(xw.bw, r)
}

// Close ends the document and flushes it.
func (xw *Writer) Close() error {
	xw.encode(xml.EndElement{Name: xml.Name{Local: "tv"}})
	xw.flushEncoder()
	xw.writeString("\n")
	if xw.err != nil {
		return xw.err
	}
	return xw.bw.Flush()
}

func (xw *Writer) element(name string, attrs []xml.Attr, text string) {
	start := xml.StartElement{Name: xml.Name{Local: name}, Attr: attrs}
	xw.encode(start)
	if text != "" {
		xw.encode(xml.CharData(text))
	}
	xw.encode(start.End())
}

func (xw *Writer) encode(t xml.Token) {
	if xw.err != nil {
		return
	}
	xw.err = xw.enc.EncodeToken(t)
}

func (xw *Writer) flushEncoder() {
	if xw.err != nil {
		return
	}
	xw.err = xw.enc.Flush()
}

func (xw *Writer) writeString(s string) {
	if xw.err != nil {
		return
	}
	_, xw.err = xw.bw.WriteString(s)
}
