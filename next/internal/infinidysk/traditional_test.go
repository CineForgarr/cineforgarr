package infinidysk

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestTraditionalSABBoundedReceiptAndCompletion(t *testing.T) {
	var receiptID = "sab-fixture-1"
	var name, status, storage = "", "Queued", ""
	var submissions int
	var mu sync.Mutex
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Query().Get("mode") {
		case "addfile":
			if r.Method != "POST" || r.URL.Query().Get("cat") != "movies" {
				t.Error("incorrect submission request")
				w.WriteHeader(400)
				return
			}
			f, h, err := r.FormFile("name")
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			f.Close()
			name = h.Filename
			submissions++
			w.WriteHeader(http.StatusServiceUnavailable) // Provider accepted; client did not receive the receipt.
		case "queue", "history":
			mode := r.URL.Query().Get("mode")
			rows := []slot{}
			if (mode == "queue" && status == "Queued") || (mode == "history" && status != "Queued") {
				rows = append(rows, slot{ID: receiptID, Filename: name, NZBName: name, Storage: storage, Status: status, Category: "movies"})
			}
			json.NewEncoder(w).Encode(map[string]any{mode: map[string]any{"slots": rows, "noofslots": len(rows)}})
		default:
			t.Errorf("unexpected provider operation")
			w.WriteHeader(400)
		}
	}))
	defer handler.Close()
	sab, err := New(handler.URL, "synthetic-only", Options{})
	if err != nil {
		t.Fatal(err)
	}
	traditional, err := NewTraditional(sab, "movies", "/fixtures/completed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := traditional.Submit(t.Context(), "fixture-intent", []byte("<nzb/>")); err == nil {
		t.Fatal("lost reply was accepted")
	}
	matches, err := traditional.Reconcile(t.Context(), "fixture-intent")
	mu.Lock()
	sent := submissions
	mu.Unlock()
	if err != nil || len(matches) != 1 || matches[0].ID != receiptID || sent != 1 {
		t.Fatalf("%v %v %d", matches, err, sent)
	}
	for _, tt := range []struct {
		status, path string
		want         TraditionalState
		relative     string
		failure      bool
	}{
		{"Queued", "", TraditionalQueued, "", false},
		{"Extracting", "/fixtures/completed/working", TraditionalUnknown, "", false},
		{"Failed", "/fixtures/completed/failed", TraditionalFailed, "", false},
		{"Completed", "/fixtures/completed/movie-01", TraditionalComplete, "movie-01", false},
		{"Completed", "/fixtures/completed/../out", TraditionalUnknown, "", true},
		{"Completed", "/fixtures/completed-other/out", TraditionalUnknown, "", true},
	} {
		mu.Lock()
		status, storage = tt.status, tt.path
		mu.Unlock()
		got, relative, err := traditional.Observe(t.Context(), matches[0])
		if got != tt.want || relative != tt.relative || (err != nil) != tt.failure {
			t.Errorf("%s: %s %q %v", tt.status, got, relative, err)
		}
	}
	mu.Lock()
	status, storage = "Completed", "/fixtures/completed/movie"
	mu.Unlock()
	wrong := matches[0]
	wrong.Filename = "other.nzb"
	if _, _, err := traditional.Observe(t.Context(), wrong); !errors.Is(err, ErrReceiptAmbiguous) {
		t.Fatalf("receipt mismatch: %v", err)
	}
}
