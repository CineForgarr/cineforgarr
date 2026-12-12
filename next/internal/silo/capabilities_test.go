package silo

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// capabilityServer answers the three capability documents with scripted
// bodies or statuses; every other route fails the test.
type capabilityServer struct {
	t                       *testing.T
	scan, catalog, playback string
	scanStatus, playStatus  int
}

func (s capabilityServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	reply := func(status int, body string) {
		if status != 0 && status != http.StatusOK {
			http.Error(w, `{"title":"fixture"}`, status)
			return
		}
		fmt.Fprint(w, body)
	}
	switch r.URL.Path {
	case "/silo/api/v2/scan/capabilities":
		reply(s.scanStatus, s.scan)
	case "/silo/api/v2/admin/catalog/capabilities":
		reply(0, s.catalog)
	case "/silo/api/v2/admin/playback-history/capabilities":
		reply(s.playStatus, s.playback)
	default:
		s.t.Errorf("capability discovery made a non-capability request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

// Capabilities are usable only when the server says available and allowed
// and the specific features the coordinator relies on are present.
// Anything missing, degraded, denied or unparseable is not a capability.
func TestCapabilityMatrixFailsClosed(t *testing.T) {
	const (
		scanOK     = `{"state":"available","allowed":true}`
		catalogOK  = `{"state":"available","allowed":true,"item_listing":true,"item_file_paths":true}`
		playbackOK = `{"state":"available","allowed":true,"available":true,"watch_measurement":true}`
	)
	for _, tc := range []struct {
		name                    string
		srv                     capabilityServer
		autoscan, catalog, play bool
		fault                   int // expected Fault status; 0 means success
	}{
		{"all_available", capabilityServer{scan: scanOK, catalog: catalogOK, playback: playbackOK}, true, true, true, 0},
		{"scan_degraded", capabilityServer{scan: `{"state":"degraded","allowed":true}`, catalog: catalogOK, playback: playbackOK}, false, true, true, 0},
		{"scan_not_allowed", capabilityServer{scan: `{"state":"available","allowed":false}`, catalog: catalogOK, playback: playbackOK}, false, true, true, 0},
		{"scan_allowed_missing", capabilityServer{scan: `{"state":"available"}`, catalog: catalogOK, playback: playbackOK}, false, true, true, 0},
		{"catalog_without_file_paths", capabilityServer{scan: scanOK, catalog: `{"state":"available","allowed":true,"item_listing":true,"item_file_paths":false}`, playback: playbackOK}, true, false, true, 0},
		{"catalog_without_listing", capabilityServer{scan: scanOK, catalog: `{"state":"available","allowed":true,"item_file_paths":true}`, playback: playbackOK}, true, false, true, 0},
		{"catalog_unknown_state", capabilityServer{scan: scanOK, catalog: `{"state":"maintenance","allowed":true,"item_listing":true,"item_file_paths":true}`, playback: playbackOK}, true, false, true, 0},
		{"playback_without_watch_measurement", capabilityServer{scan: scanOK, catalog: catalogOK, playback: `{"state":"available","allowed":true,"available":true}`}, true, true, false, 0},
		{"playback_history_unavailable", capabilityServer{scan: scanOK, catalog: catalogOK, playback: `{"state":"available","allowed":true,"available":false,"watch_measurement":true}`}, true, true, false, 0},
		{"playback_scope_denied", capabilityServer{scan: scanOK, catalog: catalogOK, playStatus: http.StatusForbidden}, true, true, false, 0},
		{"playback_route_absent", capabilityServer{scan: scanOK, catalog: catalogOK, playStatus: http.StatusNotFound}, true, true, false, 0},
		// A server error is an outage, not "no playback capability".
		{"playback_server_error", capabilityServer{scan: scanOK, catalog: catalogOK, playStatus: http.StatusInternalServerError}, false, false, false, 500},
		{"scan_rate_limited", capabilityServer{scanStatus: http.StatusTooManyRequests, catalog: catalogOK, playback: playbackOK}, false, false, false, 429},
		{"malformed_document", capabilityServer{scan: `{"state":`, catalog: catalogOK, playback: playbackOK}, false, false, false, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.srv.t = t
			srv := httptest.NewServer(tc.srv)
			defer srv.Close()
			c, err := NewHTTP(srv.URL+"/silo", "sa_fixture", HTTPOptions{Client: srv.Client(),
				Libraries: []LibraryMap{{LocalRoot: "/library/tv/", SiloRoot: "/media/tv", LibraryID: "3"}}})
			if err != nil {
				t.Fatal(err)
			}
			caps, err := c.Capabilities(context.Background())
			switch {
			case tc.fault == 0 && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.fault == -1 && err == nil:
				t.Fatal("malformed capability document accepted")
			case tc.fault > 0:
				var f *Fault
				if !errors.As(err, &f) || f.Status != tc.fault {
					t.Fatalf("want fault %d, got %v", tc.fault, err)
				}
			}
			if caps.Autoscan != tc.autoscan || caps.Catalog != tc.catalog || caps.PlaybackProgress != tc.play || caps.Accessible {
				t.Fatalf("capabilities %+v", caps)
			}
		})
	}
}
