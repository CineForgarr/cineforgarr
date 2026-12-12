package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/health"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

var doctorSeverity = map[string]health.Severity{
	"storage_incident":     health.Critical,
	"indexing_unconfirmed": health.Info,
}

var doctorTitle = map[string]string{
	"storage_incident":                    "Storage incident",
	"acquisition_needs_review":            "Acquisition needs review",
	"asset_missing":                       "Previously confirmed unavailable",
	"previously_imported_episodes_absent": "Imported episodes verified absent",
	"incomplete_import":                   "Import has not completed",
	"indexing_unconfirmed":                "Media-server indexing unconfirmed",
	"repeated_acquisition_failure":        "Repeated acquisition failures",
}

// healthIssues gathers the current warnings from recorded evidence only. It
// contacts no provider and changes nothing.
func (s *Server) healthIssues(ctx context.Context, now time.Time) ([]health.Issue, error) {
	var out []health.Issue
	report, err := s.Acquire.DiagnoseLibrary(ctx, now)
	if err != nil {
		return nil, err
	}
	for _, f := range report.Findings {
		sev, ok := doctorSeverity[f.Code]
		if !ok {
			sev = health.Warning
		}
		title := doctorTitle[f.Code]
		if title == "" {
			title = strings.ReplaceAll(f.Code, "_", " ")
		}
		link := doctorLink(f.Media, f.Subject)
		detail := f.Title
		if f.Affected > 0 {
			detail = fmt.Sprintf("%s · %d affected", f.Title, f.Affected)
		}
		out = append(out, health.Issue{Key: fmt.Sprintf("doctor:%s:%s:%d", f.Code, f.Media, f.Subject), Source: "doctor", Code: f.Code,
			Severity: sev, Title: title, Detail: detail, Link: link,
			Fingerprint: health.Fingerprint(f.Code, strconv.Itoa(f.Affected), f.Reason)})
	}
	if s.Scheduler != nil {
		tasks, err := s.Scheduler.Tasks(ctx, []scheduler.State{scheduler.Intervention}, 200)
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			out = append(out, health.Issue{Key: "queue:" + t.Kind + ":" + t.Subject, Source: "queue", Code: "requires_intervention",
				Severity: health.Warning, Title: "Scheduled work needs review", Detail: strings.ReplaceAll(t.Kind, "_", " ") + " · " + t.Subject + detailSuffix(t.Detail),
				Link: "/queue", Fingerprint: health.Fingerprint(t.Detail)})
		}
	}
	idx, err := s.Acquire.Indexers(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range idx {
		if !c.Enabled {
			continue
		}
		until, err := s.Acquire.IndexerCooldown(ctx, c.Key, now)
		if err != nil {
			return nil, err
		}
		if !until.IsZero() {
			out = append(out, health.Issue{Key: "indexer:" + c.Key + ":cooldown", Source: "indexer", Code: "indexer_cooldown",
				Severity: health.Warning, Title: "Indexer cooling down", Detail: c.Label + " is skipped until " + until.UTC().Format(time.RFC3339),
				Link: "/indexers", Fingerprint: health.Fingerprint("cooldown")})
		}
	}
	if s.Resources != nil {
		snap := s.Resources.Current()
		if snap.Conditions.Pressure > scheduler.PressureNormal {
			sev, level := health.Warning, "elevated"
			if snap.Conditions.Pressure >= scheduler.PressureCritical {
				sev, level = health.Critical, "critical"
			}
			signals := slices.Sorted(slices.Values(snap.Signals))
			out = append(out, health.Issue{Key: "resources:pressure", Source: "resources", Code: "resource_pressure", Severity: sev,
				Title: "Resource pressure " + level, Detail: strings.Join(signals, ", "), Link: "/infrastructure",
				Fingerprint: health.Fingerprint(level, strings.Join(signals, ","))})
		}
	}
	return out, nil
}

// doctorLink matches the Doctor's media names: storage, movie, series.
func doctorLink(media string, subject int64) string {
	switch media {
	case "movie":
		return "/movies/" + strconv.FormatInt(subject, 10)
	case "series":
		return "/series/" + strconv.FormatInt(subject, 10)
	}
	return "/infrastructure"
}

func detailSuffix(d string) string {
	if d == "" {
		return ""
	}
	if len(d) > 160 {
		d = d[:160]
	}
	return " · " + d
}

func (s *Server) calendarRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/calendar", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		entries, err := s.Acquire.Calendar(r.Context(), q.Get("from"), q.Get("to"), s.now())
		if errors.Is(err, acquire.ErrCalendarRange) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"from": q.Get("from"), "to": q.Get("to"), "entries": entries})
	})
}

func (s *Server) healthRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		now := s.now()
		issues, err := s.healthIssues(r.Context(), now)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if s.Health == nil {
			writeJSON(w, http.StatusOK, health.View{At: now.UnixMilli(), Active: append([]health.Issue{}, issues...), Acknowledged: []health.Issue{}, History: []health.Ack{}})
			return
		}
		v, err := s.Health.View(r.Context(), issues, now)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	})
	m.HandleFunc("POST /api/v1/health/acknowledgements", func(w http.ResponseWriter, r *http.Request) {
		if s.Health == nil {
			writeError(w, http.StatusConflict, "acknowledgements are not configured")
			return
		}
		var body struct {
			Key         string `json:"key"`
			Fingerprint string `json:"fingerprint"`
		}
		if !decode(w, r, &body) {
			return
		}
		now := s.now()
		issues, err := s.healthIssues(r.Context(), now)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		by := "operator"
		if sess := sessionFrom(r.Context()); sess != nil {
			by = sess.Username
		}
		switch err := s.Health.Acknowledge(r.Context(), issues, body.Key, body.Fingerprint, by, now); {
		case errors.Is(err, health.ErrUnknownIssue), errors.Is(err, health.ErrStale):
			writeError(w, http.StatusConflict, err.Error())
		case err != nil:
			s.fail(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}
