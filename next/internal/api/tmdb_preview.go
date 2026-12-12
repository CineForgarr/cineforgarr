package api

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

type TMDBPreview interface {
	Preview(context.Context, string, string) ([]tmdb.Match, error)
}

var previewPoster = regexp.MustCompile(`^/[A-Za-z0-9_-]{1,120}\.(?:jpg|jpeg|png|webp)$`)

type tmdbPreviewResult struct {
	Media     string `json:"media"`
	TMDBID    int64  `json:"tmdb_id"`
	Title     string `json:"title"`
	Date      string `json:"date,omitempty"`
	PosterURL string `json:"poster_url,omitempty"`
}

func (s *Server) tmdbPreviewRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/catalog/tmdb-preview", func(w http.ResponseWriter, r *http.Request) {
		if s.MetadataPreview == nil {
			writeError(w, http.StatusServiceUnavailable, "read-only TMDB preview is not configured")
			return
		}
		media, query := r.URL.Query().Get("media"), strings.TrimSpace(r.URL.Query().Get("q"))
		kind := media
		if media == "series" {
			kind = "tv"
		} else if media != "movie" {
			s.fail(w, r, badRequest("media must be movie or series"))
			return
		}
		if query == "" || utf8.RuneCountInString(query) > 100 {
			s.fail(w, r, badRequest("enter 1 to 100 characters"))
			return
		}
		matches, err := s.MetadataPreview.Preview(r.Context(), kind, query)
		if err != nil {
			s.metadataFail(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		out := struct {
			Source   string              `json:"source"`
			ReadOnly bool                `json:"read_only"`
			Results  []tmdbPreviewResult `json:"results"`
		}{Source: "tmdb", ReadOnly: true, Results: []tmdbPreviewResult{}}
		for i, match := range matches {
			if i == 20 {
				break
			}
			row := tmdbPreviewResult{Media: media, TMDBID: match.TMDBID, Title: match.Title, Date: match.Date}
			if previewPoster.MatchString(match.Poster) {
				row.PosterURL = "https://image.tmdb.org/t/p/w500" + match.Poster
			}
			out.Results = append(out.Results, row)
		}
		writeJSON(w, http.StatusOK, out)
	})
}
