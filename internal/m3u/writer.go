package m3u

import (
	"bufio"
	"io"
	"strings"
)

// Attr is one ordered key/value pair to write. Empty values are skipped.
type Attr struct {
	Key   string
	Value string
}

// Item is one entry to write.
type Item struct {
	Attrs     []Attr
	Title     string
	URL       string
	Referrer  string
	UserAgent string
}

// Writer emits an extended M3U playlist.
type Writer struct {
	w   *bufio.Writer
	err error
}

// NewWriter writes the #EXTM3U header with the given attributes.
func NewWriter(w io.Writer, header ...Attr) *Writer {
	pw := &Writer{w: bufio.NewWriter(w)}
	pw.write("#EXTM3U")
	pw.writeAttrs(header)
	pw.write("\n")
	return pw
}

// Write adds one item.
func (pw *Writer) Write(it Item) {
	pw.write("#EXTINF:-1")
	pw.writeAttrs(it.Attrs)
	pw.write("," + clean(it.Title) + "\n")
	if it.Referrer != "" {
		pw.write("#EXTVLCOPT:http-referrer=" + clean(it.Referrer) + "\n")
	}
	if it.UserAgent != "" {
		pw.write("#EXTVLCOPT:http-user-agent=" + clean(it.UserAgent) + "\n")
	}
	pw.write(clean(it.URL) + "\n")
}

// Close flushes buffered output and reports the first error.
func (pw *Writer) Close() error {
	if pw.err != nil {
		return pw.err
	}
	return pw.w.Flush()
}

func (pw *Writer) writeAttrs(attrs []Attr) {
	for _, a := range attrs {
		v := clean(a.Value)
		if v == "" {
			continue
		}
		// M3U has no escaping, so a double quote would end the value early.
		pw.write(" " + a.Key + `="` + strings.ReplaceAll(v, `"`, "'") + `"`)
	}
}

func (pw *Writer) write(s string) {
	if pw.err != nil {
		return
	}
	_, pw.err = pw.w.WriteString(s)
}

var lineBreaks = strings.NewReplacer("\r", " ", "\n", " ")

func clean(s string) string {
	return strings.TrimSpace(lineBreaks.Replace(s))
}
