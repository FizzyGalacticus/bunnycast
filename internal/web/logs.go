package web

import (
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/FizzyGalacticus/bunnycast/internal/logbook"
)

// retentionJSON is a retention in the units the UI edits it in.
type retentionJSON struct {
	RegularHours float64        `json:"regularHours"`
	ErrorDays    float64        `json:"errorDays"`
	Defaults     *retentionJSON `json:"defaults,omitempty"`
}

func toRetentionJSON(r logbook.Retention) retentionJSON {
	return retentionJSON{RegularHours: r.Regular.Hours(), ErrorDays: r.Errors.Hours() / 24}
}

func (r retentionJSON) retention() logbook.Retention {
	return logbook.Retention{
		Regular: time.Duration(math.Round(r.RegularHours * float64(time.Hour))),
		Errors:  time.Duration(math.Round(r.ErrorDays * 24 * float64(time.Hour))),
	}
}

// logs returns stored log records, newest first. ?level= is the lowest
// level shown (debug, info, warn or error), ?q= filters by text and
// ?before= pages back from a record's id.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := logbook.Query{Text: v.Get("q")}
	if lv := v.Get("level"); lv != "" {
		var level slog.Level
		if err := level.UnmarshalText([]byte(lv)); err != nil {
			writeError(w, http.StatusBadRequest, "level must be debug, info, warn or error")
			return
		}
		q.MinLevel = level
	}
	q.Before, _ = strconv.ParseInt(v.Get("before"), 10, 64)
	q.Limit, _ = strconv.Atoi(v.Get("limit"))
	page, err := s.logbook.Query(r.Context(), q)
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) clearLogs(w http.ResponseWriter, r *http.Request) {
	if err := s.logbook.Clear(r.Context()); err != nil {
		s.serverError(w, err)
		return
	}
	s.logger.Info("logs cleared")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) logRetention(w http.ResponseWriter, r *http.Request) {
	ret, err := s.logbook.Retention(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.writeRetention(w, ret)
}

func (s *Server) saveLogRetention(w http.ResponseWriter, r *http.Request) {
	var body retentionJSON
	if !readJSON(w, r, &body) {
		return
	}
	saved, err := s.logbook.SetRetention(r.Context(), body.retention())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.writeRetention(w, saved)
}

func (s *Server) resetLogRetention(w http.ResponseWriter, r *http.Request) {
	ret, err := s.logbook.ResetRetention(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.writeRetention(w, ret)
}

func (s *Server) writeRetention(w http.ResponseWriter, r logbook.Retention) {
	res := toRetentionJSON(r)
	d := toRetentionJSON(s.logbook.Defaults())
	res.Defaults = &d
	writeJSON(w, http.StatusOK, res)
}
