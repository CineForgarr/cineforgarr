package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

type previewFixture func(context.Context, string, string) ([]tmdb.Match, error)

func (f previewFixture) Preview(ctx context.Context, kind, query string) ([]tmdb.Match, error) {
	return f(ctx, kind, query)
}

func TestTMDBPreviewIsAuthenticatedReadOnlyAndRestrictsArtwork(t *testing.T) {
	h := newHarness(t)
	h.expect(h.do("GET", "/api/v1/catalog/tmdb-preview?media=series&q=synthetic", nil), http.StatusUnauthorized)
	h.signIn()
	h.expect(h.do("GET", "/api/v1/catalog/tmdb-preview?media=series&q=synthetic", nil), http.StatusServiceUnavailable)
	h.srv.MetadataPreview = previewFixture(func(_ context.Context, kind, query string) ([]tmdb.Match, error) {
		if kind != "tv" || query != "synthetic" {
			t.Fatalf("request %q %q", kind, query)
		}
		return []tmdb.Match{{TMDBID: 22, Title: "Fixture", Poster: "/good.jpg"}, {TMDBID: 23, Title: "Fixture Two", Poster: "//outside.invalid/a.jpg"}}, nil
	})
	h.h = h.srv.Handler()
	w := h.do("GET", "/api/v1/catalog/tmdb-preview?media=series&q=synthetic", nil)
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "img-src 'self' data: https://image.tmdb.org;") {
		t.Fatalf("preview CSP: %s", w.Header().Get("Content-Security-Policy"))
	}
	var result = decodeAs[struct {
		ReadOnly bool                `json:"read_only"`
		Results  []tmdbPreviewResult `json:"results"`
	}](t, h.expectRaw(w, http.StatusOK))
	if !result.ReadOnly || len(result.Results) != 2 || result.Results[0].PosterURL != "https://image.tmdb.org/t/p/w500/good.jpg" ||
		result.Results[1].PosterURL != "" || result.Results[0].Media != "series" {
		t.Fatalf("preview=%+v", result)
	}
	h.expect(h.do("GET", "/api/v1/series/22", nil), http.StatusNotFound)
}
