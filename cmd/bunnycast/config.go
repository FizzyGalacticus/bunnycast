package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/logbook"
	"github.com/FizzyGalacticus/bunnycast/internal/sources"
	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
)

// appName is the command and binary name.
const appName = "bunnycast"

// envPrefix namespaces the environment variables that mirror each flag,
// e.g. -refresh-interval is BUNNYCAST_REFRESH_INTERVAL.
const envPrefix = "BUNNYCAST_"

type config struct {
	addr             string
	dataDir          string
	baseURL          string
	refreshInterval  time.Duration
	guideInterval    time.Duration
	guidePast        time.Duration
	guideFallback    bool
	probeConcurrency int
	probeTimeout     time.Duration
	iptvOrgAPI       string
	userAgent        string
	ffmpeg           string
	transcodeHW      string
	vaapiDevice      string
	transcodeHeight  int
	transcodeBitrate int
	transcodeMax     int
	logLevel         slog.Level
	logFormat        string
	logRetention     time.Duration
	errorRetention   time.Duration
	healthcheck      bool
	showVersion      bool
}

// parseConfig reads flags, falling back to BUNNYCAST_* environment variables
// and then to defaults. Flags win over the environment.
func parseConfig(args []string, getenv func(string) string, output io.Writer) (config, error) {
	var cfg config
	fs := flag.NewFlagSet(appName, flag.ContinueOnError)
	fs.SetOutput(output)

	fs.StringVar(&cfg.addr, "addr", ":8080", "address to listen on")
	fs.StringVar(&cfg.dataDir, "data-dir", "data", "directory for the database, download cache and guide")
	fs.StringVar(&cfg.baseURL, "base-url", "", "URL media servers use to reach this app, e.g. http://192.168.1.10:8080 (default: derived from each request)")
	fs.DurationVar(&cfg.refreshInterval, "refresh-interval", 12*time.Hour, "how often to refresh sources")
	fs.DurationVar(&cfg.guideInterval, "guide-interval", 6*time.Hour, "how often to rebuild the guide from fresh guide data")
	fs.DurationVar(&cfg.guidePast, "guide-past", 6*time.Hour, "how much past programming to keep in the guide")
	fs.BoolVar(&cfg.guideFallback, "guide-fallback", true, "search epgshare01's guides by name for lineup channels no other guide covers")
	fs.IntVar(&cfg.probeConcurrency, "probe-concurrency", 16, "how many streams to check at once")
	fs.DurationVar(&cfg.probeTimeout, "probe-timeout", 10*time.Second, "how long to wait for a stream when checking it")
	fs.StringVar(&cfg.iptvOrgAPI, "iptv-org-api", sources.DefaultIPTVOrgAPI, "iptv-org API used for channel metadata")
	fs.StringVar(&cfg.userAgent, "user-agent", "", "User-Agent for downloads (default: a desktop browser)")
	fs.StringVar(&cfg.ffmpeg, "ffmpeg", "ffmpeg", "ffmpeg binary used for transcoding")
	fs.StringVar(&cfg.transcodeHW, "transcode-hw", transcode.HWNone, "transcode hardware acceleration: none or vaapi")
	fs.StringVar(&cfg.vaapiDevice, "vaapi-device", "/dev/dri/renderD128", "VA-API render device")
	fs.IntVar(&cfg.transcodeHeight, "transcode-max-height", 1080, "scale transcoded video down to at most this height")
	fs.IntVar(&cfg.transcodeBitrate, "transcode-bitrate", 4000, "transcoded video bitrate in kbit/s")
	fs.IntVar(&cfg.transcodeMax, "transcode-sessions", 2, "maximum channels transcoding at once (viewers of a channel share one transcode)")
	fs.TextVar(&cfg.logLevel, "log-level", slog.LevelInfo, "log level: debug, info, warn or error")
	fs.StringVar(&cfg.logFormat, "log-format", "text", "log format: text or json")
	fs.DurationVar(&cfg.logRetention, "log-retention", logbook.DefaultRetention.Regular, "default for how long the Logs view keeps routine records (changeable in the UI)")
	fs.DurationVar(&cfg.errorRetention, "log-error-retention", logbook.DefaultRetention.Errors, "default for how long the Logs view keeps errors (changeable in the UI)")
	fs.BoolVar(&cfg.healthcheck, "healthcheck", false, "check that a server on -addr is healthy, then exit")
	fs.BoolVar(&cfg.showVersion, "version", false, "print the version and exit")

	if err := applyEnv(fs, getenv); err != nil {
		return config{}, err
	}
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return cfg, cfg.validate()
}

// applyEnv sets each flag from its environment variable, if present.
func applyEnv(fs *flag.FlagSet, getenv func(string) string) error {
	var errs []error
	fs.VisitAll(func(f *flag.Flag) {
		name := envName(f.Name)
		value := getenv(name)
		if value == "" {
			return
		}
		if err := f.Value.Set(value); err != nil {
			errs = append(errs, fmt.Errorf("invalid %s=%q: %w", name, value, err))
		}
	})
	return errors.Join(errs...)
}

func envName(flagName string) string {
	return envPrefix + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

func (c config) validate() error {
	var errs []error
	if c.refreshInterval < time.Minute {
		errs = append(errs, fmt.Errorf("-refresh-interval must be at least 1m, got %s", c.refreshInterval))
	}
	if c.guideInterval < time.Minute {
		errs = append(errs, fmt.Errorf("-guide-interval must be at least 1m, got %s", c.guideInterval))
	}
	if c.guidePast < 0 {
		errs = append(errs, errors.New("-guide-past must not be negative"))
	}
	if c.probeConcurrency < 1 {
		errs = append(errs, errors.New("-probe-concurrency must be at least 1"))
	}
	if c.probeTimeout < time.Second {
		errs = append(errs, fmt.Errorf("-probe-timeout must be at least 1s, got %s", c.probeTimeout))
	}
	if c.dataDir == "" {
		errs = append(errs, errors.New("-data-dir is required"))
	}
	if c.baseURL != "" {
		if u, err := url.Parse(c.baseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("-base-url must be an http(s) URL, got %q", c.baseURL))
		}
	}
	if c.transcodeHW != transcode.HWNone && c.transcodeHW != transcode.HWVAAPI {
		errs = append(errs, fmt.Errorf("-transcode-hw must be none or vaapi, got %q", c.transcodeHW))
	}
	if c.transcodeHeight < 144 {
		errs = append(errs, errors.New("-transcode-max-height must be at least 144"))
	}
	if c.transcodeBitrate < 100 {
		errs = append(errs, errors.New("-transcode-bitrate must be at least 100"))
	}
	if c.transcodeMax < 1 {
		errs = append(errs, errors.New("-transcode-sessions must be at least 1"))
	}
	if c.logFormat != "text" && c.logFormat != "json" {
		errs = append(errs, fmt.Errorf("-log-format must be text or json, got %q", c.logFormat))
	}
	if err := c.retention().Validate(); err != nil {
		errs = append(errs, fmt.Errorf("-log-retention, -log-error-retention: %w", err))
	}
	return errors.Join(errs...)
}

func (c config) retention() logbook.Retention {
	return logbook.Retention{Regular: c.logRetention, Errors: c.errorRetention}
}

// healthURL turns a listen address into a URL on the loopback interface.
func (c config) healthURL() string {
	host, port := splitAddr(c.addr)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":" + port + "/healthz"
}

func splitAddr(addr string) (host, port string) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return addr, "80"
	}
	host = strings.Trim(addr[:i], "[]")
	port = addr[i+1:]
	if _, err := strconv.Atoi(port); err != nil || port == "" {
		port = "80"
	}
	return host, port
}

func (c config) logger(w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: c.logLevel}
	if c.logFormat == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}
