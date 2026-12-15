package guide

import (
	"context"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/fetch"
)

// Fallback names guides to search by channel name for lineup channels
// that no other guide covers.
type Fallback interface {
	// Guides returns guide URLs for channels of country (an ISO code such
	// as "US"), best first.
	Guides(ctx context.Context, country string) []string
}

// DefaultEPGShareBase is where epgshare01 publishes its guides.
const DefaultEPGShareBase = "https://epgshare01.online/epgshare01/"

// epgShareIndexAge is how long the list of guide files is reused.
const epgShareIndexAge = 24 * time.Hour

var epgShareFileRE = regexp.MustCompile(`epg_ripper_([A-Z0-9_]+)\.xml\.gz`)

// EPGShare finds epgshare01's guides for a country: "US2",
// "US_LOCALS1" and so on for the US.
type EPGShare struct {
	getter fetch.Getter
	base   string
	logger *slog.Logger
}

var _ Fallback = (*EPGShare)(nil)

// NewEPGShare returns an EPGShare that reads the file list at base
// through getter.
func NewEPGShare(getter fetch.Getter, base string, logger *slog.Logger) *EPGShare {
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return &EPGShare{getter: getter, base: base, logger: logger}
}

// Guides implements Fallback.
func (e *EPGShare) Guides(ctx context.Context, country string) []string {
	country = strings.ToUpper(country)
	if country == "GB" {
		country = "UK"
	}
	if country == "" || country == "ALL" {
		return nil
	}
	path, err := e.getter.Get(ctx, e.base, epgShareIndexAge)
	if err != nil {
		e.logger.Warn("epgshare01 file list unavailable", "err", err)
		return nil
	}
	page, err := os.ReadFile(path)
	if err != nil {
		e.logger.Warn("epgshare01 file list unreadable", "err", err)
		return nil
	}
	return epgShareFiles(e.base, string(page), country)
}

// epgShareFiles picks a country's guide files from the index page: the
// country's own ("US1", "US2"), then its special ones ("US_LOCALS1"), so
// the smaller national guides are searched first.
func epgShareFiles(base, page, country string) []string {
	var files []string
	for _, m := range epgShareFileRE.FindAllStringSubmatch(page, -1) {
		stem := m[1]
		rest, ok := strings.CutPrefix(stem, country)
		if !ok || (rest != "" && !isDigits(rest) && !strings.HasPrefix(rest, "_")) {
			continue
		}
		if url := base + m[0]; !slices.Contains(files, url) {
			files = append(files, url)
		}
	}
	// "US2" sorts before "US_LOCALS1" because '2' < '_'.
	slices.Sort(files)
	return files
}

func isDigits(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}
