// Package probe checks whether streams are up and, for HLS, reads the
// master playlist to learn their best resolution and codecs.
package probe

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
)

// maxBody is how much of a response is read: enough for any master
// playlist or the first transport stream packets.
const maxBody = 256 * 1024

// Target is a stream to check.
type Target struct {
	ID        string
	URL       string
	Referrer  string
	UserAgent string
}

// Option configures a Prober.
type Option func(*Prober)

// WithClient sets the HTTP client.
func WithClient(c *http.Client) Option {
	return func(p *Prober) { p.client = c }
}

// WithTimeout bounds each check.
func WithTimeout(d time.Duration) Option {
	return func(p *Prober) { p.timeout = d }
}

// WithUserAgent sets the User-Agent used when a stream names none.
func WithUserAgent(ua string) Option {
	return func(p *Prober) { p.userAgent = ua }
}

// Prober checks streams.
type Prober struct {
	client    *http.Client
	timeout   time.Duration
	userAgent string
	now       func() time.Time
}

// New returns a Prober.
func New(opts ...Option) *Prober {
	p := &Prober{
		client:    &http.Client{},
		timeout:   10 * time.Second,
		userAgent: fetch.DefaultUserAgent,
		now:       time.Now,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Probe checks one stream. It never fails: an unreachable stream is
// reported as offline.
func (p *Prober) Probe(ctx context.Context, t Target) catalog.ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	res := p.check(ctx, t)
	res.CheckedAt = p.now()
	return res
}

func (p *Prober) check(ctx context.Context, t Target) catalog.ProbeResult {
	start := p.now()
	res := catalog.ProbeResult{Status: catalog.StatusOffline}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.URL, nil)
	if err != nil {
		return res
	}
	ua := t.UserAgent
	if ua == "" {
		ua = p.userAgent
	}
	req.Header.Set("User-Agent", ua)
	if t.Referrer != "" {
		req.Header.Set("Referer", t.Referrer)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return res
	}
	defer func() { _ = resp.Body.Close() }()
	res.LatencyMS = int(p.now().Sub(start).Milliseconds())
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return res
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil && len(body) == 0 {
		return res
	}
	body = bytes.TrimPrefix(body, []byte("\ufeff"))
	switch {
	case bytes.HasPrefix(bytes.TrimSpace(body), []byte("#EXTM3U")):
		v, ok := bestVariant(body)
		if !ok && !bytes.Contains(body, []byte("#EXTINF")) && !bytes.Contains(body, []byte("#EXT-X-")) {
			// A playlist with no segments or variants plays nothing.
			return res
		}
		res.Height, res.Codecs = v.height, v.codecs
	case len(body) == 0:
		return res
	}
	res.Status = catalog.StatusOnline
	return res
}

type variant struct {
	height    int
	bandwidth int
	codecs    string
}

// bestVariant picks the highest resolution (then bandwidth) variant from an
// HLS master playlist.
func bestVariant(playlist []byte) (variant, bool) {
	var best variant
	found := false
	sc := bufio.NewScanner(bytes.NewReader(playlist))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		attrs, ok := strings.CutPrefix(line, "#EXT-X-STREAM-INF:")
		if !ok {
			continue
		}
		v := parseVariant(attrs)
		if !found || v.height > best.height || (v.height == best.height && v.bandwidth > best.bandwidth) {
			best, found = v, true
		}
	}
	return best, found
}

func parseVariant(attrs string) variant {
	var v variant
	for _, kv := range splitAttrs(attrs) {
		key, value, _ := strings.Cut(kv, "=")
		value = strings.Trim(value, `"`)
		switch strings.ToUpper(key) {
		case "RESOLUTION":
			_, h, _ := strings.Cut(value, "x")
			v.height, _ = strconv.Atoi(h)
		case "BANDWIDTH":
			v.bandwidth, _ = strconv.Atoi(value)
		case "CODECS":
			v.codecs = value
		}
	}
	return v
}

// splitAttrs splits an HLS attribute list on commas outside quotes.
func splitAttrs(s string) []string {
	var out []string
	inQuote := false
	start := 0
	for i, r := range s {
		switch r {
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// Run checks every target with at most concurrency checks at once, calling
// onResult as each finishes. It returns when all are done or ctx ends.
func (p *Prober) Run(ctx context.Context, targets []Target, concurrency int, onResult func(Target, catalog.ProbeResult)) {
	jobs := make(chan Target)
	var wg sync.WaitGroup
	for range max(concurrency, 1) {
		wg.Go(func() {
			for t := range jobs {
				onResult(t, p.Probe(ctx, t))
			}
		})
	}
	defer wg.Wait()
	defer close(jobs)
	for _, t := range targets {
		select {
		case jobs <- t:
		case <-ctx.Done():
			return
		}
	}
}
