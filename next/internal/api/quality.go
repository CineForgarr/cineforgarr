package api

import (
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

func (s *Server) qualityRoutes(m *http.ServeMux) {
	m.HandleFunc("PUT /api/v1/profiles/{key}", func(w http.ResponseWriter, r *http.Request) {
		var p release.Profile
		if !decode(w, r, &p) {
			return
		}
		if p.Key != r.PathValue("key") {
			s.fail(w, r, badRequest("profile key does not match the route"))
			return
		}
		if err := p.Validate(); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if err := s.Acquire.SaveProfile(r.Context(), p); err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("POST /api/v1/profiles/preview", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Profile  release.Profile `json:"profile"`
			Releases []struct {
				Title string `json:"title"`
				Size  int64  `json:"size_bytes"`
			} `json:"releases"`
		}
		if !decode(w, r, &p) {
			return
		}
		if err := p.Profile.Validate(); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if len(p.Releases) == 0 || len(p.Releases) > 30 {
			s.fail(w, r, badRequest("provide between 1 and 30 release samples"))
			return
		}
		candidates := make([]release.Candidate, 0, len(p.Releases))
		for i, entry := range p.Releases {
			if strings.TrimSpace(entry.Title) == "" || len(entry.Title) > 240 || entry.Size < 0 ||
				strings.ContainsAny(entry.Title, ":/?\\") || strings.IndexFunc(entry.Title, unicode.IsControl) >= 0 {
				s.fail(w, r, badRequest("provide release names, not URLs, paths, or credentials"))
				return
			}
			candidates = append(candidates, release.Parse(strconv.Itoa(i+1), entry.Title, entry.Size))
		}
		ranked, rejected := release.Evaluate(candidates, p.Profile.Selection)
		for i := range ranked {
			ranked[i].Title = ""
		}
		if rejected == nil {
			rejected = []release.Rejection{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ranked": ranked, "rejected": rejected})
	})
}
