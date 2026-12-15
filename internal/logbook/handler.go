package logbook

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

// Entry is one stored log record.
type Entry struct {
	ID      int64      `json:"id"`
	Time    time.Time  `json:"time"`
	Level   slog.Level `json:"level"`
	Message string     `json:"msg"`
	Attrs   []Attr     `json:"attrs,omitempty"`
}

// Attr is one key and value of a record, flattened: groups become dotted
// keys.
type Attr struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// handler tees records into a Book. It formats attributes on the caller's
// goroutine (cheap, and the record's values may change once Handle
// returns) and leaves all I/O to the book's writer.
type handler struct {
	next   slog.Handler
	book   *Book
	attrs  []Attr
	prefix string
}

var _ slog.Handler = (*handler)(nil)

func (h *handler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	err := h.next.Handle(ctx, r)
	e := Entry{Time: r.Time, Level: r.Level, Message: r.Message}
	if n := len(h.attrs) + r.NumAttrs(); n > 0 {
		e.Attrs = make([]Attr, 0, n)
		e.Attrs = append(e.Attrs, h.attrs...)
	}
	r.Attrs(func(a slog.Attr) bool {
		e.Attrs = appendAttr(e.Attrs, h.prefix, a)
		return true
	})
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	h.book.enqueue(e)
	return err
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	n := *h
	n.next = h.next.WithAttrs(attrs)
	n.attrs = slices.Clip(h.attrs)
	for _, a := range attrs {
		n.attrs = appendAttr(n.attrs, h.prefix, a)
	}
	return &n
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	n := *h
	n.next = h.next.WithGroup(name)
	n.prefix = h.prefix + name + "."
	return &n
}

func appendAttr(out []Attr, prefix string, a slog.Attr) []Attr {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return out
	}
	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p += a.Key + "."
		}
		for _, g := range a.Value.Group() {
			out = appendAttr(out, p, g)
		}
		return out
	}
	// A nil error or similar formats as "<nil>"; it says nothing.
	if a.Value.Kind() == slog.KindAny && a.Value.Any() == nil {
		return out
	}
	return append(out, Attr{Key: prefix + a.Key, Value: a.Value.String()})
}
