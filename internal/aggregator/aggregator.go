// Package aggregator runs the application: it refreshes sources on a
// schedule, rebuilds the guide when the lineup changes, checks streams on
// request, and renders the playlist for media servers.
package aggregator

import (
	"context"
	"crypto/sha1" //nolint:gosec // Stable IDs, not security.
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/guide"
	"github.com/FizzyGalacticus/bunnycast/internal/probe"
	"github.com/FizzyGalacticus/bunnycast/internal/sources"
)

// ErrBusy is returned when the requested job is already running.
var ErrBusy = errors.New("already running")

const (
	guideFile       = "guide.xml.gz"
	guideResultFile = "guide.json"
	// guideDebounce batches lineup edits into one guide rebuild.
	guideDebounce = 3 * time.Second
	// refreshWorkers bounds how many sources download at once.
	refreshWorkers = 4
)

// Store is the catalog the service works on.
type Store interface {
	Sources(ctx context.Context) ([]catalog.Source, error)
	SyncBuiltins(ctx context.Context, defs []catalog.Source) error
	ReplaceSource(ctx context.Context, src catalog.Source, chans []catalog.Channel) error
	RecordSourceError(ctx context.Context, id, msg string) error
	AddSource(ctx context.Context, src catalog.Source) error
	Channels(ctx context.Context, ids []string) (map[string]catalog.Channel, error)
	Lineup(ctx context.Context, start int) ([]catalog.LineupEntry, error)
	SetProbe(ctx context.Context, id string, r catalog.ProbeResult) error
	Setting(ctx context.Context, key, fallback string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

var _ Store = (*catalog.Store)(nil)

// Fetcher downloads sources.
type Fetcher interface {
	Reference(ctx context.Context) (*sources.Reference, error)
	Fetch(ctx context.Context, src catalog.Source, ref *sources.Reference) ([]catalog.Channel, error)
}

var _ Fetcher = (*sources.Loader)(nil)

// GuideBuilder writes guide files.
type GuideBuilder interface {
	Build(ctx context.Context, targets []guide.Target, extra []string, dest string) (guide.Result, error)
}

var _ GuideBuilder = (*guide.Builder)(nil)

// Prober checks streams.
type Prober interface {
	Run(ctx context.Context, targets []probe.Target, concurrency int, onResult func(probe.Target, catalog.ProbeResult))
}

var _ Prober = (*probe.Prober)(nil)

// Option configures a Service.
type Option func(*Service)

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option {
	return func(s *Service) { s.logger = l }
}

// WithRefreshInterval sets how often sources are refreshed.
func WithRefreshInterval(d time.Duration) Option {
	return func(s *Service) { s.refreshInterval = d }
}

// WithGuideInterval sets how often the guide is rebuilt with fresh data.
func WithGuideInterval(d time.Duration) Option {
	return func(s *Service) { s.guideInterval = d }
}

// WithProbeConcurrency sets how many streams are checked at once.
func WithProbeConcurrency(n int) Option {
	return func(s *Service) { s.probeConcurrency = n }
}

// WithTranscoding tells the service whether this server can transcode.
// Without it, playlists never point at the transcoder, whatever the
// settings say.
func WithTranscoding(available bool) Option {
	return func(s *Service) { s.canTranscode = available }
}

// Service coordinates refreshes, guide builds and stream checks.
type Service struct {
	store   Store
	fetcher Fetcher
	builder GuideBuilder
	prober  Prober
	dataDir string
	logger  *slog.Logger

	refreshInterval  time.Duration
	guideInterval    time.Duration
	probeConcurrency int
	canTranscode     bool

	refreshReq chan []string
	guideReq   chan struct{}

	mu     sync.Mutex
	status Status
}

// New returns a Service writing its outputs under dataDir.
func New(store Store, fetcher Fetcher, builder GuideBuilder, prober Prober, dataDir string, opts ...Option) *Service {
	s := &Service{
		store: store, fetcher: fetcher, builder: builder, prober: prober, dataDir: dataDir,
		logger:           slog.New(slog.DiscardHandler),
		refreshInterval:  12 * time.Hour,
		guideInterval:    6 * time.Hour,
		probeConcurrency: 16,
		refreshReq:       make(chan []string, 1),
		guideReq:         make(chan struct{}, 1),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.status.Guide.Last = s.loadGuideResult()
	return s
}

// GuidePath is where the current guide is written.
func (s *Service) GuidePath() string {
	return filepath.Join(s.dataDir, guideFile)
}

// Status reports what the service is doing.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Service) update(fn func(*Status)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.status)
}

// Run refreshes stale sources, then keeps everything current until ctx
// ends.
func (s *Service) Run(ctx context.Context) {
	if stale := s.staleSources(ctx); len(stale) > 0 {
		s.refresh(ctx, stale)
		s.buildGuide(ctx)
	} else if s.guideStale() {
		s.buildGuide(ctx)
	}

	refreshTick := time.NewTicker(s.refreshInterval)
	defer refreshTick.Stop()
	guideTick := time.NewTicker(s.guideInterval)
	defer guideTick.Stop()
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	defer debounce.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case ids := <-s.refreshReq:
			s.refresh(ctx, ids)
			s.buildGuide(ctx)
		case <-refreshTick.C:
			s.refresh(ctx, nil)
			s.buildGuide(ctx)
		case <-guideTick.C:
			s.buildGuide(ctx)
		case <-s.guideReq:
			debounce.Reset(guideDebounce)
		case <-debounce.C:
			s.buildGuide(ctx)
		}
	}
}

// RequestRefresh queues a refresh of the given sources, or all enabled
// ones when ids is empty.
func (s *Service) RequestRefresh(ids []string) error {
	if s.Status().Refresh.Running {
		return ErrBusy
	}
	select {
	case s.refreshReq <- ids:
		return nil
	default:
		return ErrBusy
	}
}

// RequestGuide asks for a guide rebuild soon. Calls in quick succession
// lead to one rebuild.
func (s *Service) RequestGuide() {
	select {
	case s.guideReq <- struct{}{}:
	default:
	}
}

// staleSources returns the enabled sources due a refresh.
func (s *Service) staleSources(ctx context.Context) []string {
	all, err := s.store.Sources(ctx)
	if err != nil {
		s.logger.Error("list sources", "err", err)
		return nil
	}
	var stale []string
	for _, src := range all {
		if src.Enabled && time.Since(src.LastRefresh) >= s.refreshInterval {
			stale = append(stale, src.ID)
		}
	}
	return stale
}

func (s *Service) guideStale() bool {
	info, err := os.Stat(s.GuidePath())
	return err != nil || time.Since(info.ModTime()) >= s.guideInterval
}

// refresh downloads the given sources (all enabled when ids is empty).
func (s *Service) refresh(ctx context.Context, ids []string) {
	all, err := s.store.Sources(ctx)
	if err != nil {
		s.logger.Error("list sources", "err", err)
		return
	}
	var todo []catalog.Source
	for _, src := range all {
		if (len(ids) == 0 && src.Enabled) || slices.Contains(ids, src.ID) {
			todo = append(todo, src)
		}
	}
	if len(todo) == 0 {
		return
	}

	started := time.Now()
	s.update(func(st *Status) {
		st.Refresh = RefreshStatus{Running: true, Started: &started, Total: len(todo)}
	})
	s.logger.Info("refreshing sources", "count", len(todo))

	ref, err := s.fetcher.Reference(ctx)
	if err != nil {
		// Channels still load, just with less metadata.
		s.logger.Warn("iptv-org metadata unavailable", "err", err)
	}

	jobs := make(chan catalog.Source)
	var wg sync.WaitGroup
	var failed sync.Map
	for range refreshWorkers {
		wg.Go(func() {
			for src := range jobs {
				if err := s.refreshOne(ctx, src, ref); err != nil {
					failed.Store(src.ID, err.Error())
				}
				s.update(func(st *Status) { st.Refresh.Done++ })
			}
		})
	}
	for _, src := range todo {
		select {
		case jobs <- src:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()

	finished := time.Now()
	var errs []string
	failed.Range(func(k, v any) bool {
		errs = append(errs, fmt.Sprintf("%s: %s", k, v))
		return true
	})
	slices.Sort(errs)
	s.update(func(st *Status) {
		st.Refresh.Running = false
		st.Refresh.Finished = &finished
		st.Refresh.Errors = errs
	})
	s.logger.Info("refreshed sources", "count", len(todo), "failed", len(errs), "took", finished.Sub(started).Round(time.Millisecond))
}

func (s *Service) refreshOne(ctx context.Context, src catalog.Source, ref *sources.Reference) error {
	chans, err := s.fetcher.Fetch(ctx, src, ref)
	if err == nil && len(chans) == 0 {
		// An empty list is almost always a broken upstream; keep the old one.
		err = errors.New("source returned no channels")
	}
	if err != nil {
		s.logger.Warn("source refresh failed", "source", src.ID, "err", err)
		if rerr := s.store.RecordSourceError(context.WithoutCancel(ctx), src.ID, err.Error()); rerr != nil {
			s.logger.Error("record source error", "source", src.ID, "err", rerr)
		}
		return err
	}
	if err := s.store.ReplaceSource(ctx, src, chans); err != nil {
		s.logger.Error("store source", "source", src.ID, "err", err)
		return err
	}
	s.logger.Debug("source refreshed", "source", src.ID, "channels", len(chans))
	return nil
}

// buildGuide rebuilds the guide for the current lineup.
func (s *Service) buildGuide(ctx context.Context) {
	settings, err := s.Settings(ctx)
	if err != nil {
		s.logger.Error("load settings", "err", err)
		return
	}
	entries, err := s.store.Lineup(ctx, settings.StartNumber)
	if err != nil {
		s.logger.Error("load lineup", "err", err)
		return
	}
	targets := make([]guide.Target, len(entries))
	for i, e := range entries {
		targets[i] = guide.Target{OutID: e.Channel.ID, Name: e.Name(), Logo: e.Logo(), Number: e.Number, Country: e.Channel.Country, Refs: e.GuideRefs()}
	}
	extra := slices.Clone(settings.ExtraGuides)
	if all, err := s.store.Sources(ctx); err == nil {
		for _, src := range all {
			if src.Enabled && src.GuideURL != "" {
				extra = append(extra, src.GuideURL)
			}
		}
	}

	s.update(func(st *Status) { st.Guide.Running = true })
	res, err := s.builder.Build(ctx, targets, extra, s.GuidePath())
	s.update(func(st *Status) {
		st.Guide.Running = false
		st.Guide.Error = ""
		if err != nil {
			st.Guide.Error = err.Error()
			return
		}
		st.Guide.Last = &res
	})
	if err != nil {
		s.logger.Error("build guide", "err", err)
		return
	}
	s.saveGuideResult(res)
	s.logger.Info("built guide", "channels", res.Channels, "matched", res.Matched, "programmes", res.Programmes, "took", res.Duration)
}

func (s *Service) loadGuideResult() *guide.Result {
	b, err := os.ReadFile(filepath.Join(s.dataDir, guideResultFile))
	if err != nil {
		return nil
	}
	var res guide.Result
	if json.Unmarshal(b, &res) != nil {
		return nil
	}
	return &res
}

func (s *Service) saveGuideResult(res guide.Result) {
	b, err := json.Marshal(res)
	if err == nil {
		err = os.WriteFile(filepath.Join(s.dataDir, guideResultFile), b, 0o644)
	}
	if err != nil {
		s.logger.Warn("save guide result", "err", err)
	}
}

// StartCheck probes the given channels in the background. With no IDs it
// checks the whole lineup.
func (s *Service) StartCheck(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		entries, err := s.store.Lineup(ctx, 1)
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			ids = append(ids, e.Channel.ID)
		}
	}
	chans, err := s.store.Channels(ctx, ids)
	if err != nil {
		return 0, err
	}
	targets := make([]probe.Target, 0, len(chans))
	for _, id := range ids {
		if c, ok := chans[id]; ok {
			targets = append(targets, probe.Target{ID: c.ID, URL: c.URL, Referrer: c.Referrer, UserAgent: c.UserAgent})
		}
	}

	s.mu.Lock()
	if s.status.Check.Running {
		s.mu.Unlock()
		return 0, ErrBusy
	}
	started := time.Now()
	s.status.Check = CheckStatus{Running: true, Total: len(targets), Started: &started}
	s.mu.Unlock()

	// The check outlives the request that started it.
	go s.check(context.WithoutCancel(ctx), targets)
	return len(targets), nil
}

func (s *Service) check(ctx context.Context, targets []probe.Target) {
	s.prober.Run(ctx, targets, s.probeConcurrency, func(t probe.Target, r catalog.ProbeResult) {
		if err := s.store.SetProbe(ctx, t.ID, r); err != nil {
			s.logger.Error("record probe", "channel", t.ID, "err", err)
		}
		s.update(func(st *Status) {
			st.Check.Done++
			if r.Status == catalog.StatusOnline {
				st.Check.Online++
			}
		})
	})
	finished := time.Now()
	s.update(func(st *Status) {
		st.Check.Running = false
		st.Check.Finished = &finished
	})
	s.logger.Info("checked streams", "count", len(targets), "online", s.Status().Check.Online)
}

// NewSource is a playlist the user adds.
type NewSource struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	GuideURL string `json:"guideUrl"`
	Country  string `json:"country"`
	Language string `json:"language"`
}

// AddSource stores a user playlist and queues its first refresh.
func (s *Service) AddSource(ctx context.Context, ns NewSource) (catalog.Source, error) {
	ns.Name = strings.TrimSpace(ns.Name)
	ns.URL = strings.TrimSpace(ns.URL)
	if err := validURL(ns.URL); err != nil {
		return catalog.Source{}, fmt.Errorf("playlist URL: %w", err)
	}
	if ns.GuideURL != "" {
		if err := validURL(ns.GuideURL); err != nil {
			return catalog.Source{}, fmt.Errorf("guide URL: %w", err)
		}
	}
	if ns.Name == "" {
		ns.Name = ns.URL
	}
	sum := sha1.Sum([]byte(ns.URL)) //nolint:gosec // Stable IDs, not security.
	src := catalog.Source{
		ID:       "custom-" + hex.EncodeToString(sum[:])[:8],
		Name:     ns.Name,
		Provider: "Custom",
		Kind:     catalog.KindM3U,
		URL:      ns.URL,
		GuideURL: ns.GuideURL,
		Country:  strings.ToUpper(strings.TrimSpace(ns.Country)),
		Language: strings.ToLower(strings.TrimSpace(ns.Language)),
		Enabled:  true,
	}
	if err := s.store.AddSource(ctx, src); err != nil {
		return catalog.Source{}, err
	}
	if err := s.RequestRefresh([]string{src.ID}); err != nil {
		s.logger.Info("new source will load with the next refresh", "source", src.ID)
	}
	return src, nil
}

func validURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http or https URL")
	}
	return nil
}
