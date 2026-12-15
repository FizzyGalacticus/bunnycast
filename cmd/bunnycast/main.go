// Command bunnycast aggregates free IPTV sources into one searchable catalog,
// lets you pick channels in a web UI, and serves the picks as an M3U
// playlist and XMLTV guide for Jellyfin and other media servers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	// Bundle CA roots so HTTPS works in a scratch container with no
	// system certificate store.
	_ "golang.org/x/crypto/x509roots/fallback"

	"github.com/FizzyGalacticus/bunnycast/internal/aggregator"
	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
	"github.com/FizzyGalacticus/bunnycast/internal/guide"
	"github.com/FizzyGalacticus/bunnycast/internal/logbook"
	"github.com/FizzyGalacticus/bunnycast/internal/probe"
	"github.com/FizzyGalacticus/bunnycast/internal/sources"
	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
	"github.com/FizzyGalacticus/bunnycast/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const shutdownTimeout = 10 * time.Second

// builtinSources lists the sources registered at startup; tests replace it
// to stay off the network.
var builtinSources = sources.Builtins

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, appName+":", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, err := parseConfig(args, getenv, stderr)
	if err != nil {
		return err
	}

	switch {
	case cfg.showVersion:
		_, err := fmt.Fprintln(stdout, version)
		return err
	case cfg.healthcheck:
		return healthcheck(ctx, cfg.healthURL())
	}

	logger := cfg.logger(stderr)
	ln, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return err
	}
	return serve(ctx, cfg, ln, logger)
}

// serve wires the application together and runs it until ctx is canceled.
func serve(ctx context.Context, cfg config, ln net.Listener, logger *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := os.MkdirAll(cfg.dataDir, 0o755); err != nil {
		return fmt.Errorf("data dir: %w", err)
	}
	// Keep recent records for the Logs view. Everything still goes to
	// stdout as well; the book only adds a copy, written in the background.
	book, err := logbook.Open(ctx, filepath.Join(cfg.dataDir, "logs.db"),
		logbook.WithDefaults(cfg.retention()),
		logbook.WithLogger(logger),
	)
	if err != nil {
		return err
	}
	// The book outlives everything else, so it captures the shutdown.
	bookCtx, stopBook := context.WithCancel(context.WithoutCancel(ctx))
	bookDone := make(chan struct{})
	go func() {
		book.Run(bookCtx)
		close(bookDone)
	}()
	defer func() {
		stopBook()
		<-bookDone
		_ = book.Close()
	}()
	logger = slog.New(book.Handler(logger.Handler()))

	store, err := catalog.Open(ctx, filepath.Join(cfg.dataDir, appName+".db"))
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if err := store.SyncBuiltins(ctx, builtinSources()); err != nil {
		return fmt.Errorf("register sources: %w", err)
	}

	cacheOpts := []fetch.Option{fetch.WithLogger(logger)}
	if cfg.userAgent != "" {
		cacheOpts = append(cacheOpts, fetch.WithUserAgent(cfg.userAgent))
	}
	cache, err := fetch.New(filepath.Join(cfg.dataDir, "cache"), cacheOpts...)
	if err != nil {
		return err
	}

	tc := transcode.New(
		transcode.WithFFmpeg(cfg.ffmpeg),
		transcode.WithHW(cfg.transcodeHW, cfg.vaapiDevice),
		transcode.WithMaxHeight(cfg.transcodeHeight),
		transcode.WithVideoBitrate(cfg.transcodeBitrate),
		transcode.WithMaxSessions(cfg.transcodeMax),
		transcode.WithLogger(logger),
		transcode.WithRelaxedHLS(transcode.SupportsRelaxedHLS(ctx, cfg.ffmpeg)),
	)
	guideOpts := []guide.Option{
		guide.WithMaxAge(cfg.guideInterval),
		guide.WithPast(cfg.guidePast),
		guide.WithGenerator(appName),
		guide.WithLogger(logger),
	}
	if cfg.guideFallback {
		guideOpts = append(guideOpts, guide.WithFallback(guide.NewEPGShare(cache, guide.DefaultEPGShareBase, logger)))
	}
	svc := aggregator.New(store,
		sources.NewLoader(cache, sources.WithAPIBase(cfg.iptvOrgAPI), sources.WithLogger(logger)),
		guide.NewBuilder(cache, guideOpts...),
		probe.New(probe.WithTimeout(cfg.probeTimeout)),
		cfg.dataDir,
		aggregator.WithLogger(logger),
		aggregator.WithRefreshInterval(cfg.refreshInterval),
		aggregator.WithGuideInterval(cfg.guideInterval),
		aggregator.WithProbeConcurrency(cfg.probeConcurrency),
		aggregator.WithTranscoding(tc.Available()),
	)

	webOpts := []web.Option{web.WithLogger(logger), web.WithVersion(version), web.WithTranscoder(tc), web.WithLogbook(book)}
	if cfg.baseURL != "" {
		webOpts = append(webOpts, web.WithBaseURL(cfg.baseURL))
	}
	srv := &http.Server{
		Handler:           web.NewServer(store, svc, webOpts...),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// Large guides take a while on slow links; live transcodes lift
		// this per request.
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  2 * time.Minute,
		ErrorLog:     slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	done := make(chan struct{})
	go func() {
		svc.Run(ctx)
		close(done)
	}()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	logger.Info("serving "+appName,
		"addr", ln.Addr().String(),
		"version", version,
		"data", cfg.dataDir,
		"transcode", tc.Available(),
		"transcode_hw", cfg.transcodeHW,
	)

	select {
	case err := <-serveErr:
		cancel()
		<-done
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer shutdownCancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	<-done
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return shutdownErr
}

// healthcheck exits non-zero unless the server answers /healthz. It lets a
// scratch container define a HEALTHCHECK without shipping curl.
func healthcheck(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: %s returned %s", url, resp.Status)
	}
	return nil
}
