package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/simulation"
)

func TestSimulationRESTContract(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := acquire.Open(ctx, filepath.Join(dir, "jobs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend, err := simulation.Open(ctx, filepath.Join(dir, "remote.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	service, err := acquire.NewService(store, backend, simulation.Library{},
		acquire.Policy{DailyLimit: 1, MaxChecks: 2, Delay: time.Second, CallTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	h := (&api{store, service}).routes()
	request := func(method, path, body string, status int, contains string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != status || !strings.Contains(w.Body.String(), contains) || !strings.Contains(w.Body.String(), `"simulated":true`) {
			t.Fatalf("%s %s got %d %s", method, path, w.Code, w.Body.String())
		}
	}
	request(http.MethodGet, "/healthz", "", 200, `"status":"running"`)
	request(http.MethodPost, "/v1/intents", `{"movie":"bad"}`, 400, `"error"`)
	request(http.MethodPost, "/v1/intents", `{"movie":"tmdb:42"} null`, 400, `"error"`)
	request(http.MethodPost, "/v1/intents", `{"movie":"tmdb:42"}`, 201, `"created":true`)
	request(http.MethodPost, "/v1/intents", `{"movie":"tmdb:042"}`, 200, `"created":false`)
	request(http.MethodGet, "/v1/intents/999", "", 404, `"error"`)
	request(http.MethodPost, "/v1/pause", "", 200, `"paused":true`)
	if ok, err := service.Step(ctx); err != nil || ok {
		t.Fatal(ok, err)
	}
	request(http.MethodPost, "/v1/resume", "", 200, `"paused":false`)
	for range 8 {
		if ok, err := service.Step(ctx); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	request(http.MethodGet, "/v1/intents/1", "", 200, `"state":"indexed"`)
	request(http.MethodPost, "/v1/intents/1/cancel", "", 409, `"error"`)
	request(http.MethodPost, "/v1/intents/999/cancel", "", 404, `"error"`)
	request(http.MethodPost, "/v1/intents", `{"movie":"tmdb:43"}`, 201, `"created":true`)
	request(http.MethodPost, "/v1/intents/2/cancel", "", 200, `"canceled":true`)
	request(http.MethodPost, "/v1/intents/2/cancel", "", 200, `"canceled":true`)
	request(http.MethodGet, "/v1/intents/2", "", 200, `"state":"canceled"`)
	request(http.MethodPut, "/v1/profiles/test", `{"key":"test","label":"Fixture","selection":{"quality_fallback":["1080p"]}}`, 200, `"quality_fallback"`)
	request(http.MethodPost, "/v1/movies", `{"fixture_metadata":{"tmdb_id":44,"title":"Fixture Movie","release_date":"2024-01-01"},"profile_key":"test","root_key":"logical-root"}`, 201, `"created":true`)
	request(http.MethodPost, "/v1/movies/44/search", "", 409, `"error"`)
	request(http.MethodPatch, "/v1/movies/44/monitor", `{"monitored":true}`, 200, `"monitored":true`)
	request(http.MethodPost, "/v1/movies/44/search", "", 200, `"created":true`)
	request(http.MethodGet, "/v1/movies/44", "", 200, `"asset_evidence":[]`)
	request(http.MethodDelete, "/v1/movies/44", "", 200, `"media_deleted":false`)
	request(http.MethodGet, "/v1/movies/44", "", 404, `"error"`)
	j, _, err := store.Detail(ctx, 1)
	if err != nil || j.State != acquire.Indexed {
		t.Fatal(j, err)
	}
}
