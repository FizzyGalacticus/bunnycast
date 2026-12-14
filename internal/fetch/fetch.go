// Package fetch downloads remote playlists, API files and guides into an
// on-disk cache. Repeat downloads use conditional requests, and a stale copy
// is served when the upstream is unreachable, so one flaky source never
// empties the catalog.
package fetch

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// DefaultUserAgent is sent when no other is configured. Some hosts refuse
// Go's default user agent.
const DefaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// maxDownload caps any single download. The largest public guides are a few
// hundred megabytes uncompressed.
const maxDownload = 1 << 30

// Getter downloads a URL into the cache and returns the cached file path.
type Getter interface {
	Get(ctx context.Context, url string, maxAge time.Duration) (string, error)
}

// Option configures a Cache.
type Option func(*Cache)

// WithClient sets the HTTP client.
func WithClient(c *http.Client) Option {
	return func(cc *Cache) { cc.client = c }
}

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option {
	return func(cc *Cache) { cc.userAgent = ua }
}

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option {
	return func(cc *Cache) { cc.logger = l }
}

// Cache stores downloads under a directory, one file per URL.
type Cache struct {
	dir       string
	client    *http.Client
	userAgent string
	logger    *slog.Logger
	now       func() time.Time
}

var _ Getter = (*Cache)(nil)

// New returns a cache rooted at dir, creating it if needed.
func New(dir string, opts ...Option) (*Cache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	c := &Cache{
		dir:       dir,
		client:    &http.Client{Timeout: 10 * time.Minute},
		userAgent: DefaultUserAgent,
		logger:    slog.New(slog.DiscardHandler),
		now:       time.Now,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

type meta struct {
	URL          string    `json:"url"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"lastModified,omitempty"`
	Fetched      time.Time `json:"fetched"`
}

// Get returns the path of a cached copy of url. A copy younger than maxAge
// is used as is; otherwise the server is asked whether it changed. When the
// download fails and an older copy exists, that copy is returned with a
// logged warning.
func (c *Cache) Get(ctx context.Context, url string, maxAge time.Duration) (string, error) {
	key := cacheKey(url)
	dataPath := filepath.Join(c.dir, key)
	metaPath := dataPath + ".json"

	m, haveMeta := readMeta(metaPath)
	_, statErr := os.Stat(dataPath)
	cached := haveMeta && statErr == nil && m.URL == url
	if cached && c.now().Sub(m.Fetched) < maxAge {
		return dataPath, nil
	}
	if !cached {
		m = meta{URL: url}
	}

	err := c.download(ctx, dataPath, &m, cached)
	if err == nil {
		m.Fetched = c.now()
		return dataPath, writeMeta(metaPath, m)
	}
	if cached && ctx.Err() == nil {
		c.logger.Warn("download failed, using cached copy", "url", url, "err", err, "age", c.now().Sub(m.Fetched).Round(time.Second))
		return dataPath, nil
	}
	return "", err
}

func (c *Cache) download(ctx context.Context, dataPath string, m *meta, conditional bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept-Encoding", "gzip")
	if conditional {
		if m.ETag != "" {
			req.Header.Set("If-None-Match", m.ETag)
		}
		if m.LastModified != "" {
			req.Header.Set("If-Modified-Since", m.LastModified)
		}
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotModified && conditional:
		return nil
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("GET %s: %s", m.URL, resp.Status)
	}

	body := io.Reader(resp.Body)
	// Setting Accept-Encoding ourselves turns off the transport's
	// transparent decompression, so undo the transfer encoding here. A
	// .gz file served as such stays compressed; Open handles that.
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return fmt.Errorf("GET %s: %w", m.URL, err)
		}
		defer func() { _ = gz.Close() }()
		body = gz
	}

	if err := writeAtomic(dataPath, io.LimitReader(body, maxDownload)); err != nil {
		return fmt.Errorf("GET %s: %w", m.URL, err)
	}
	m.ETag = resp.Header.Get("ETag")
	m.LastModified = resp.Header.Get("Last-Modified")
	return nil
}

// Open opens a cached file, transparently decompressing gzip content.
func Open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(f, 64*1024)
	magic, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		_ = f.Close()
		return nil, err
	}
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		return &readCloser{Reader: gz, closers: []io.Closer{gz, f}}, nil
	}
	return &readCloser{Reader: br, closers: []io.Closer{f}}, nil
}

type readCloser struct {
	io.Reader
	closers []io.Closer
}

func (r *readCloser) Close() error {
	var errs []error
	for _, c := range r.closers {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

func cacheKey(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:12])
}

func readMeta(path string) (meta, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return meta{}, false
	}
	var m meta
	if json.Unmarshal(b, &m) != nil {
		return meta{}, false
	}
	return m, true
}

func writeMeta(path string, m meta) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// writeAtomic writes r to path via a temporary file, so readers never see a
// partial download.
func writeAtomic(path string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dl-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
