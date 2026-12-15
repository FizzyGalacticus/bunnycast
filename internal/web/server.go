// Package web serves the JSON API, the generated playlist and guide, and
// the embedded browser UI.
package web

import (
	"context"
	"embed"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/aggregator"
	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/logbook"
	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
)

//go:embed all:ui
var uiFS embed.FS

// Logos come from many hosts, so images are allowed from anywhere.
const contentSecurityPolicy = "default-src 'self'; img-src * data:; style-src 'self'; script-src 'self'; " +
	"connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

// Catalog is the channel store the API reads and edits.
type Catalog interface {
	Search(ctx context.Context, q catalog.Query) (catalog.Page, error)
	Facets(ctx context.Context, includeAdult bool) (*catalog.Facets, error)
	Channels(ctx context.Context, ids []string) (map[string]catalog.Channel, error)
	AddToLineup(ctx context.Context, ids []string) (int, error)
	RemoveFromLineup(ctx context.Context, ids []string) error
	ReorderLineup(ctx context.Context, ids []string) error
	UpdateLineupEntry(ctx context.Context, id string, o catalog.Override) error
	Sources(ctx context.Context) ([]catalog.Source, error)
	SetSourceEnabled(ctx context.Context, id string, enabled bool) error
	DeleteSource(ctx context.Context, id string) error
}

var _ Catalog = (*catalog.Store)(nil)

// App is the running application the API controls.
type App interface {
	Status() aggregator.Status
	Lineup(ctx context.Context) ([]aggregator.LineupItem, error)
	WritePlaylist(ctx context.Context, w io.Writer, baseURL, mode string) error
	GuidePath() string
	StreamChannel(ctx context.Context, id string) (catalog.Channel, error)
	RequestRefresh(ids []string) error
	RequestGuide()
	StartCheck(ctx context.Context, ids []string) (int, error)
	AddSource(ctx context.Context, ns aggregator.NewSource) (catalog.Source, error)
	Settings(ctx context.Context) (aggregator.Settings, error)
	SaveSettings(ctx context.Context, st aggregator.Settings) (aggregator.Settings, error)
}

var _ App = (*aggregator.Service)(nil)

// Transcoder re-encodes streams for the /transcode endpoint.
type Transcoder interface {
	Stream(ctx context.Context, w io.Writer, key string, target transcode.Target) error
	Info() transcode.Info
}

var _ Transcoder = (*transcode.Transcoder)(nil)

// Logbook holds recent log records for the Logs view.
type Logbook interface {
	Query(ctx context.Context, q logbook.Query) (logbook.Page, error)
	Clear(ctx context.Context) error
	Defaults() logbook.Retention
	Retention(ctx context.Context) (logbook.Retention, error)
	SetRetention(ctx context.Context, r logbook.Retention) (logbook.Retention, error)
	ResetRetention(ctx context.Context) (logbook.Retention, error)
}

var _ Logbook = (*logbook.Book)(nil)

// Option configures a Server.
type Option func(*Server)

// WithLogger sets the request logger.
func WithLogger(l *slog.Logger) Option {
	return func(s *Server) { s.logger = l }
}

// WithVersion sets the version reported by /api/status.
func WithVersion(v string) Option {
	return func(s *Server) { s.version = v }
}

// WithBaseURL fixes the URL media servers use to reach the application,
// instead of deriving it from each request.
func WithBaseURL(u string) Option {
	return func(s *Server) { s.baseURL = strings.TrimSuffix(u, "/") }
}

// WithTranscoder enables the /transcode endpoint.
func WithTranscoder(t Transcoder) Option {
	return func(s *Server) { s.transcoder = t }
}

// WithLogbook enables the /api/logs endpoints.
func WithLogbook(b Logbook) Option {
	return func(s *Server) { s.logbook = b }
}

// Server routes API, output and UI requests.
type Server struct {
	catalog    Catalog
	app        App
	transcoder Transcoder
	logbook    Logbook
	logger     *slog.Logger
	version    string
	baseURL    string
	handler    http.Handler
}

var _ http.Handler = (*Server)(nil)

// NewServer returns a Server.
func NewServer(c Catalog, app App, opts ...Option) *Server {
	s := &Server{
		catalog: c,
		app:     app,
		logger:  slog.New(slog.DiscardHandler),
		version: "dev",
	}
	for _, opt := range opts {
		opt(s)
	}
	s.handler = s.routes()
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/channels", s.searchChannels)
	mux.HandleFunc("GET /api/channels/{id}", s.getChannel)
	mux.HandleFunc("GET /api/facets", s.facets)
	mux.HandleFunc("GET /api/lineup", s.lineup)
	mux.HandleFunc("POST /api/lineup", s.addToLineup)
	mux.HandleFunc("POST /api/lineup/remove", s.removeFromLineup)
	mux.HandleFunc("PUT /api/lineup/order", s.reorderLineup)
	mux.HandleFunc("PUT /api/lineup/{id}", s.updateLineupEntry)
	mux.HandleFunc("GET /api/sources", s.listSources)
	mux.HandleFunc("POST /api/sources", s.addSource)
	mux.HandleFunc("PATCH /api/sources/{id}", s.updateSource)
	mux.HandleFunc("DELETE /api/sources/{id}", s.deleteSource)
	mux.HandleFunc("POST /api/refresh", s.refresh)
	mux.HandleFunc("POST /api/guide", s.buildGuide)
	mux.HandleFunc("POST /api/check", s.check)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.saveSettings)
	if s.logbook != nil {
		mux.HandleFunc("GET /api/logs", s.logs)
		mux.HandleFunc("DELETE /api/logs", s.clearLogs)
		mux.HandleFunc("GET /api/logs/retention", s.logRetention)
		mux.HandleFunc("PUT /api/logs/retention", s.saveLogRetention)
		mux.HandleFunc("DELETE /api/logs/retention", s.resetLogRetention)
	}
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})

	mux.HandleFunc("GET /playlist.m3u", s.playlist)
	mux.HandleFunc("GET /playlist.m3u8", s.playlist)
	mux.HandleFunc("GET /guide.xml", s.guide)
	mux.HandleFunc("GET /guide.xml.gz", s.guideGzip)
	mux.HandleFunc("GET /stream/{id}", s.stream)
	mux.HandleFunc("GET /transcode/{id}", s.transcode)
	// Without this, GET would also answer HEAD: a HEAD request would start
	// ffmpeg and "stream" into a body that is never sent, forever, holding
	// its connection, so a media server that probes with HEAD and then
	// reuses the connection for GET waits for a response that never comes.
	mux.HandleFunc("HEAD /transcode/{id}", s.transcodeHead)

	mux.Handle("GET /", staticHandler())
	return s.logRequests(securityHeaders(mux))
}

func staticHandler() http.Handler {
	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		// The embed directive guarantees the directory exists.
		panic(err)
	}
	files := http.FileServerFS(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Embedded files have no modification time, so ask browsers to
		// revalidate rather than cache a stale UI after an upgrade.
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the underlying writer to flush
// and lift deadlines on streaming responses.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.logger.Debug("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
		)
	})
}

// requestBaseURL is how the client reached us, honoring reverse proxies.
func (s *Server) requestBaseURL(r *http.Request) string {
	if s.baseURL != "" {
		return s.baseURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
		scheme = p
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" {
		host = strings.TrimSpace(strings.Split(h, ",")[0])
	}
	return scheme + "://" + host
}
