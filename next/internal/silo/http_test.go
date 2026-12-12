package silo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

// contractServer answers with shapes from the pinned v2 OpenAPI document.
type contractServer struct {
	t            *testing.T
	scans        []map[string]string
	catalogCalls int
	playbackDeny bool
}

func (s *contractServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer sa_test" {
		http.Error(w, `{"title":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /silo/api/v2/scan/capabilities":
		fmt.Fprint(w, `{"revision":"r1","state":"available","allowed":true}`)
	case "GET /silo/api/v2/admin/catalog/capabilities":
		fmt.Fprint(w, `{"item_listing":true,"item_listing_max_content_ids":200,"item_change_events":false,"item_match_hints":false,"item_metadata":true,"item_metadata_reset":false,"item_file_paths":true,"item_posters":true,"metadata_listing":false,"image_slot_locks":false,"episode_stills":false,"revision":"r2","state":"available","allowed":true}`)
	case "GET /silo/api/v2/admin/playback-history/capabilities":
		if s.playbackDeny {
			http.Error(w, `{"title":"permission_denied"}`, http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"available":true,"ended_before":true,"watch_measurement":true,"client_ip":true,"device_identity":true,"client_identity":true,"stream_decisions":true,"end_reason":true,"end_reason_values":[],"lifecycle_seq":true,"route_facts":true,"rich_filters":true,"session_detail":true,"series_filter":true,"revision":"r3","state":"available","allowed":true}`)
	case "POST /silo/api/v2/scan":
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Error(err)
		}
		s.scans = append(s.scans, body)
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, `{"status":"accepted","mode":"file","library_id":%q}`, body["library_id"])
	case "GET /silo/api/v2/admin/catalog/items":
		s.catalogCalls++
		q := r.URL.Query()
		if q.Get("include_file_paths") != "true" || q.Get("library_id") != "7" || q.Get("added_after") == "" || q.Get("limit") != "200" {
			s.t.Errorf("unexpected catalog query %v", q)
		}
		if q.Get("cursor") == "" {
			fmt.Fprint(w, `{"items":[{"content_id":"movie-tmdb-111","type":"movie","title":"Other","library_ids":["7"],"added_at":"2026-12-07T00:00:00.000Z","versions":[{"file_id":"40","library_id":"7","file_path":"/media/movies/Other (2020)/Other (2020).mkv"}]}],"page":{"has_more":true,"next_cursor":"c2"}}`)
			return
		}
		fmt.Fprint(w, `{"items":[{"content_id":"movie-tmdb-949","type":"movie","title":"Heat","library_ids":["7"],"added_at":"2026-12-07T00:00:00.000Z","versions":[{"file_id":"41","library_id":"7","file_path":"/media/movies/Heat (1995)/Heat (1995).mkv"}]}],"page":{"has_more":false}}`)
	case "GET /silo/api/v2/admin/playback-history":
		fmt.Fprint(w, `{"items":[{"session_id":"s1","username":"private","client_ip":"10.0.0.9","media_file_id":"41","measured":true,"played_seconds":0.4},{"session_id":"s2","username":"private","client_ip":"10.0.0.9","media_file_id":"41","measured":true,"played_seconds":12.5},{"session_id":"s3","media_file_id":"99","measured":true,"played_seconds":300}],"page":{"has_more":false}}`)
	default:
		http.NotFound(w, r)
	}
}

func newTestClient(t *testing.T, s *contractServer) (*HTTP, *httptest.Server) {
	srv := httptest.NewServer(s)
	c, err := NewHTTP(srv.URL+"/silo", "sa_test", HTTPOptions{Client: srv.Client(),
		Libraries: []LibraryMap{{LocalRoot: "/library/movies/", SiloRoot: "/media/movies", LibraryID: "7"}},
		Now:       func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func TestHTTPFollowsPinnedScanCatalogAndPlaybackContract(t *testing.T) {
	s := &contractServer{t: t}
	c, srv := newTestClient(t, s)
	defer srv.Close()
	ctx := context.Background()
	caps, err := c.Capabilities(ctx)
	if err != nil || !caps.Autoscan || !caps.Catalog || !caps.PlaybackProgress || caps.Accessible {
		t.Fatalf("caps=%+v err=%v", caps, err)
	}
	local := "/library/movies/Heat (1995)/Heat (1995).mkv"
	if err := c.Notify(ctx, local); err != nil {
		t.Fatal(err)
	}
	if len(s.scans) != 1 || s.scans[0]["library_id"] != "7" || s.scans[0]["path"] != "/media/movies/Heat (1995)/Heat (1995).mkv" {
		t.Fatalf("scan body %+v", s.scans)
	}
	files, err := c.Find(ctx, local)
	if err != nil || len(files) != 1 || files[0].ID != "41" || files[0].Path != local || files[0].Asset != "movie-tmdb-949" || s.catalogCalls != 2 {
		t.Fatalf("files=%+v err=%v calls=%d", files, err, s.catalogCalls)
	}
	ev, err := c.Observe(ctx, "41", acquire.Decoded)
	if err != nil || ev.Kind != acquire.Decoded || ev.DecodedMS != 12500 || ev.Asset != "" {
		t.Fatalf("evidence=%+v err=%v", ev, err)
	}
	if ev, _ := c.Observe(ctx, "42", acquire.Decoded); ev.Kind != "" {
		t.Fatal("another file's playback must not count")
	}
	if strings.Contains(fmt.Sprintf("%v %#v", c, c), "sa_test") {
		t.Fatal("credential leaked through formatting")
	}
}

func TestHTTPRefusesUnmappedPathsAndDegradesWithoutPlaybackScope(t *testing.T) {
	s := &contractServer{t: t, playbackDeny: true}
	c, srv := newTestClient(t, s)
	defer srv.Close()
	caps, err := c.Capabilities(context.Background())
	if err != nil || !caps.Catalog || caps.PlaybackProgress {
		t.Fatalf("a key without playback scope keeps catalog only: %+v %v", caps, err)
	}
	for _, p := range []string{"/elsewhere/x.mkv", "/library/movies", "/library/movies/../x.mkv", "relative/x.mkv"} {
		if err := c.Notify(context.Background(), p); err == nil {
			t.Errorf("Notify(%q) should be refused", p)
		}
	}
	if len(s.scans) != 0 {
		t.Fatal("no scan may be sent for an unmapped path")
	}
	bad, err := NewHTTP(srv.URL+"/silo", "wrong", HTTPOptions{Client: srv.Client(), Libraries: c.libs})
	if err != nil {
		t.Fatal(err)
	}
	var f *Fault
	if _, err := bad.Capabilities(context.Background()); !errors.As(err, &f) || f.Status != 401 || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("auth failure must be classified without echoing the key: %v", err)
	}
}

func TestHTTPFindFailsClosedOnUnboundedListing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[],"page":{"has_more":true,"next_cursor":"again"}}`)
	}))
	defer srv.Close()
	c, err := NewHTTP(srv.URL, "k", HTTPOptions{Client: srv.Client(), MaxPages: 3,
		Libraries: []LibraryMap{{LocalRoot: "/l", SiloRoot: "/m", LibraryID: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if files, err := c.Find(context.Background(), "/l/a.mkv"); err == nil || files != nil {
		t.Fatal("an unfinished listing must not be reported as absence")
	}
}
