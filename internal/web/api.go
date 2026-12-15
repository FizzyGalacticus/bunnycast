package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/aggregator"
	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
	"github.com/FizzyGalacticus/bunnycast/internal/transcode"
)

// maxBody bounds JSON request bodies.
const maxBody = 1 << 20

type statusResponse struct {
	aggregator.Status
	Version   string         `json:"version"`
	Transcode transcode.Info `json:"transcode"`
}

func (s *Server) status(w http.ResponseWriter, _ *http.Request) {
	res := statusResponse{Status: s.app.Status(), Version: s.version}
	if s.transcoder != nil {
		res.Transcode = s.transcoder.Info()
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) searchChannels(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	limit, _ := strconv.Atoi(v.Get("limit"))
	offset, _ := strconv.Atoi(v.Get("offset"))
	q := catalog.Query{
		Text:        v.Get("q"),
		Sources:     list(v["source"]),
		Providers:   list(v["provider"]),
		Countries:   list(v["country"]),
		Languages:   list(v["language"]),
		Qualities:   list(v["quality"]),
		Categories:  list(v["category"]),
		Statuses:    list(v["status"]),
		IncludeNSFW: v.Get("nsfw") == "1",
		AdultOnly:   v.Get("nsfw") == "only",
		InLineup:    v.Get("lineup"),
		Sort:        v.Get("sort"),
		Desc:        v.Get("dir") == "desc",
		Limit:       limit,
		Offset:      offset,
	}
	page, err := s.catalog.Search(r.Context(), q)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// list accepts repeated parameters and comma-separated values alike.
func list(values []string) []string {
	var out []string
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func (s *Server) getChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	chans, err := s.catalog.Channels(r.Context(), []string{id})
	if err != nil {
		s.serverError(w, err)
		return
	}
	c, ok := chans[id]
	if !ok {
		writeError(w, http.StatusNotFound, "no such channel")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) facets(w http.ResponseWriter, r *http.Request) {
	nsfw := r.URL.Query().Get("nsfw")
	f, err := s.catalog.Facets(r.Context(), nsfw == "1" || nsfw == "only")
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) lineup(w http.ResponseWriter, r *http.Request) {
	items, err := s.app.Lineup(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	if items == nil {
		items = []aggregator.LineupItem{}
	}
	writeJSON(w, http.StatusOK, items)
}

type idsRequest struct {
	IDs []string `json:"ids"`
}

func (s *Server) addToLineup(w http.ResponseWriter, r *http.Request) {
	var req idsRequest
	if !readJSON(w, r, &req) {
		return
	}
	n, err := s.catalog.AddToLineup(r.Context(), req.IDs)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.app.RequestGuide()
	writeJSON(w, http.StatusOK, map[string]int{"added": n})
}

func (s *Server) removeFromLineup(w http.ResponseWriter, r *http.Request) {
	var req idsRequest
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.catalog.RemoveFromLineup(r.Context(), req.IDs); err != nil {
		s.serverError(w, err)
		return
	}
	s.app.RequestGuide()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) reorderLineup(w http.ResponseWriter, r *http.Request) {
	var req idsRequest
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.catalog.ReorderLineup(r.Context(), req.IDs); err != nil {
		s.serverError(w, err)
		return
	}
	s.app.RequestGuide()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateLineupEntry(w http.ResponseWriter, r *http.Request) {
	var o catalog.Override
	if !readJSON(w, r, &o) {
		return
	}
	err := s.catalog.UpdateLineupEntry(r.Context(), r.PathValue("id"), o)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "channel is not in the lineup")
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.app.RequestGuide()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	srcs, err := s.catalog.Sources(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	if srcs == nil {
		srcs = []catalog.Source{}
	}
	writeJSON(w, http.StatusOK, srcs)
}

func (s *Server) addSource(w http.ResponseWriter, r *http.Request) {
	var ns aggregator.NewSource
	if !readJSON(w, r, &ns) {
		return
	}
	src, err := s.app.AddSource(r.Context(), ns)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, src)
}

func (s *Server) updateSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	id := r.PathValue("id")
	err := s.catalog.SetSourceEnabled(r.Context(), id, *req.Enabled)
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such source")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	if *req.Enabled {
		// Load a newly enabled source right away; a busy refresh will
		// pick it up next time.
		_ = s.app.RequestRefresh([]string{id})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteSource(w http.ResponseWriter, r *http.Request) {
	err := s.catalog.DeleteSource(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such source")
	case errors.Is(err, catalog.ErrBuiltin):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		s.serverError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sources []string `json:"sources"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	if err := s.app.RequestRefresh(req.Sources); err != nil {
		writeError(w, http.StatusConflict, "a refresh is already running")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) buildGuide(w http.ResponseWriter, _ *http.Request) {
	s.app.RequestGuide()
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) check(w http.ResponseWriter, r *http.Request) {
	var req idsRequest
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	n, err := s.app.StartCheck(r.Context(), req.IDs)
	if errors.Is(err, aggregator.ErrBusy) {
		writeError(w, http.StatusConflict, "a check is already running")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"count": n})
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.app.Settings(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	var st aggregator.Settings
	if !readJSON(w, r, &st) {
		return
	}
	saved, err := s.app.SaveSettings(r.Context(), st)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// playlist serves the lineup. ?mode= overrides the stream mode for this
// playlist (direct, redirect, transcode or auto), so a media server can be
// given a second tuner that transcodes, or a direct one for comparison,
// without changing the settings.
func (s *Server) playlist(w http.ResponseWriter, r *http.Request) {
	// Buffered (a lineup is small) so an error gets a proper status code
	// rather than a truncated playlist.
	var buf bytes.Buffer
	err := s.app.WritePlaylist(r.Context(), &buf, s.requestBaseURL(r), r.URL.Query().Get("mode"))
	switch {
	case errors.Is(err, aggregator.ErrStreamMode), errors.Is(err, aggregator.ErrNoTranscoder):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		s.serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = buf.WriteTo(w)
}

// guide serves the XMLTV guide, compressed on the wire when the client
// accepts it.
func (s *Server) guide(w http.ResponseWriter, r *http.Request) {
	path := s.app.GuidePath()
	f, err := os.Open(path)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "the guide has not been built yet")
		return
	}
	defer func() { _ = f.Close() }()

	h := w.Header()
	h.Set("Content-Type", "application/xml; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Add("Vary", "Accept-Encoding")
	if acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		_, _ = io.Copy(w, f)
		return
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		s.serverError(w, err)
		return
	}
	defer func() { _ = gz.Close() }()
	_, _ = io.Copy(w, gz)
}

func (s *Server) guideGzip(w http.ResponseWriter, r *http.Request) {
	f, err := os.Open(s.app.GuidePath())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "the guide has not been built yet")
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.Copy(w, f)
}

func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") && strings.ReplaceAll(q, " ", "") != "q=0" {
			return true
		}
	}
	return false
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	c, err := s.app.StreamChannel(r.Context(), r.PathValue("id"))
	if errors.Is(err, catalog.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	http.Redirect(w, r, c.URL, http.StatusFound)
}

// transcode streams a channel re-encoded to H.264/AAC MPEG-TS for as long
// as the client stays connected.
// transcodeChannel looks up the channel to transcode, answering the
// request itself (and returning false) when it cannot be transcoded.
func (s *Server) transcodeChannel(w http.ResponseWriter, r *http.Request) (catalog.Channel, bool) {
	if s.transcoder == nil || !s.transcoder.Info().Available {
		writeError(w, http.StatusServiceUnavailable, "transcoding is not available: ffmpeg is not installed")
		return catalog.Channel{}, false
	}
	c, err := s.app.StreamChannel(r.Context(), r.PathValue("id"))
	if errors.Is(err, catalog.ErrNotFound) {
		http.NotFound(w, r)
		return catalog.Channel{}, false
	}
	if err != nil {
		s.serverError(w, err)
		return catalog.Channel{}, false
	}
	return c, true
}

// transcodeHead describes the stream without starting a transcode.
func (s *Server) transcodeHead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.transcodeChannel(w, r); !ok {
		return
	}
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) transcode(w http.ResponseWriter, r *http.Request) {
	c, ok := s.transcodeChannel(w, r)
	if !ok {
		return
	}

	// A live stream runs far past the server's write timeout.
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		s.logger.Warn("transcode: cannot lift write deadline", "err", err)
	}
	fw := &flushWriter{w: w, rc: rc}
	// Keyed by channel, so every connection to a channel (a media server
	// opens several) shares one transcode.
	target := transcode.Target{Name: c.Name, URL: c.URL, Referrer: c.Referrer, UserAgent: c.UserAgent}
	err := s.transcoder.Stream(r.Context(), fw, c.ID, target)
	switch {
	case errors.Is(err, transcode.ErrBusy) && !fw.started:
		s.logger.Warn("transcode refused: all slots in use", "channel", c.ID, "name", c.Name, "sessions", s.transcoder.Info().Active)
		writeError(w, http.StatusServiceUnavailable, "all transcode slots are in use by other channels")
	case errors.Is(err, transcode.ErrNoOutput) && !fw.started:
		s.logger.Warn("transcode failed: no output in time", "channel", c.ID, "name", c.Name)
		writeError(w, http.StatusGatewayTimeout, "the source did not start in time; it may be down")
	case err != nil && !fw.started:
		s.logger.Warn("transcode failed", "channel", c.ID, "name", c.Name, "err", err)
		writeError(w, http.StatusBadGateway, "the stream could not be transcoded: "+err.Error())
	case err != nil:
		s.logger.Warn("transcode ended", "channel", c.ID, "name", c.Name, "err", err)
	}
}

// flushWriter sends each chunk immediately, so players are not starved by
// buffering, and sets the content type on the first byte.
type flushWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
}

func (f *flushWriter) Write(p []byte) (int, error) {
	if !f.started {
		f.started = true
		f.w.Header().Set("Content-Type", "video/mp2t")
		f.w.Header().Set("Cache-Control", "no-store")
	}
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.logger.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}
