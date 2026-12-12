package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type requestMetadata movies.Metadata

func (m requestMetadata) MovieDetails(context.Context, int64) (movies.Metadata, error) {
	return movies.Metadata(m), nil
}

func movieID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 32)
	if err != nil || !movies.ValidTMDBID(id) {
		fail(w, 400, "invalid movie ID")
		return 0, false
	}
	return id, true
}

func decodeFixtureBody(w http.ResponseWriter, r *http.Request, body any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<10))
	d.DisallowUnknownFields()
	if d.Decode(body) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		fail(w, http.StatusBadRequest, "expected one bounded JSON object")
		return false
	}
	return true
}

// These endpoints intentionally accept only user-provided synthetic metadata.
// They do not resolve an external provider or manage real library roots.
func (a *api) addMovieRoutes(m *http.ServeMux) {
	m.HandleFunc("PUT /v1/profiles/{key}", func(w http.ResponseWriter, r *http.Request) {
		var p release.Profile
		if !decodeFixtureBody(w, r, &p) {
			return
		}
		if p.Key != r.PathValue("key") || p.Validate() != nil {
			fail(w, 400, "invalid quality profile")
			return
		}
		if err := a.store.SaveProfile(r.Context(), p); err != nil {
			fail(w, 500, "failed to persist quality profile")
			return
		}
		respond(w, 200, map[string]any{"simulated": true, "profile": p})
	})
	m.HandleFunc("POST /v1/movies", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Metadata   movies.Metadata `json:"fixture_metadata"`
			Monitored  bool            `json:"monitored"`
			ProfileKey string          `json:"profile_key"`
			RootKey    string          `json:"root_key"`
		}
		if !decodeFixtureBody(w, r, &body) {
			return
		}
		switch _, err := a.store.Profile(r.Context(), body.ProfileKey); {
		case errors.Is(err, sql.ErrNoRows):
			fail(w, 400, "unknown quality profile")
			return
		case err != nil:
			fail(w, 400, "invalid quality profile reference")
			return
		}
		if err := a.store.RefreshMovie(r.Context(), requestMetadata(body.Metadata), body.Metadata.TMDBID, time.Now()); err != nil {
			switch {
			case errors.Is(err, movies.ErrIdentityConflict):
				fail(w, 409, "conflicting external movie identity")
			case errors.Is(err, movies.ErrInvalidMetadata):
				fail(w, 400, "invalid fixture metadata")
			default:
				fail(w, 500, "failed to cache movie metadata")
			}
			return
		}
		created, err := a.store.AddMovie(r.Context(), body.Metadata.TMDBID, body.ProfileKey, body.RootKey, body.Monitored)
		if err != nil {
			if errors.Is(err, movies.ErrInvalidMetadata) {
				fail(w, 400, "invalid movie configuration")
			} else {
				fail(w, 500, "failed to register movie")
			}
			return
		}
		status := 200
		if created {
			status = 201
			w.Header().Set("Location", "/v1/movies/"+strconv.FormatInt(body.Metadata.TMDBID, 10))
		}
		respond(w, status, map[string]any{"simulated": true, "created": created, "tmdb_id": body.Metadata.TMDBID})
	})
	m.HandleFunc("GET /v1/movies/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := movieID(w, r)
		if !ok {
			return
		}
		record, err := a.store.Movie(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 404, "movie not found")
			return
		}
		if err != nil {
			fail(w, 500, "failed to read movie")
			return
		}
		evidence, err := a.store.MovieAssets(r.Context(), id)
		if err != nil {
			fail(w, 500, "failed to read movie asset evidence")
			return
		}
		respond(w, 200, map[string]any{"simulated": true, "movie": record, "asset_evidence": evidence,
			"search_eligibility": record.SearchEligibility(time.Now())})
	})
	m.HandleFunc("PATCH /v1/movies/{id}/monitor", func(w http.ResponseWriter, r *http.Request) {
		id, ok := movieID(w, r)
		if !ok {
			return
		}
		var body struct {
			Monitored *bool `json:"monitored"`
		}
		if !decodeFixtureBody(w, r, &body) {
			return
		}
		if body.Monitored == nil {
			fail(w, 400, "monitored flag required")
			return
		}
		if err := a.store.SetMovieMonitored(r.Context(), id, *body.Monitored); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				fail(w, 404, "movie not found")
			} else {
				fail(w, 500, "failed to update movie")
			}
			return
		}
		respond(w, 200, map[string]any{"simulated": true, "monitored": *body.Monitored})
	})
	m.HandleFunc("DELETE /v1/movies/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := movieID(w, r)
		if !ok {
			return
		}
		if err := a.store.RemoveMovie(r.Context(), id, time.Now()); err != nil {
			fail(w, 500, "failed to remove monitored intent")
			return
		}
		respond(w, 200, map[string]bool{"simulated": true, "local_intent_removed": true, "media_deleted": false})
	})
	m.HandleFunc("POST /v1/movies/{id}/search", func(w http.ResponseWriter, r *http.Request) {
		id, ok := movieID(w, r)
		if !ok {
			return
		}
		intent, created, err := a.store.RequestMonitoredMovie(r.Context(), id, time.Now())
		switch {
		case errors.Is(err, acquire.ErrMovieNotEligible), errors.Is(err, acquire.ErrUnmanagedIntent):
			fail(w, 409, "movie is not eligible for a managed search")
		case err != nil:
			fail(w, 500, "failed to create managed acquisition intent")
		default:
			respond(w, 200, map[string]any{"simulated": true, "created": created, "intent": intent})
		}
	})
}
