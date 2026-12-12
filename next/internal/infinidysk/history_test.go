package infinidysk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHistoryByIDUsesExactReceiptFilter(t *testing.T) {
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	body := map[string]string{
		id: `{"status":true,"error":null,"history":{"slots":[{"nzo_id":"` + id + `","nzb_name":"cf-k.nzb","status":"Completed","storage":"/links/movies/Job","bytes":42,"fail_message":""}],"noofslots":1}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("mode") != "history" || q.Get("pageSize") != "2" || q.Get("apikey") != "k3y" {
			t.Errorf("query %v", q)
		}
		if b, ok := body[q.Get("nzo_ids")]; ok {
			fmt.Fprint(w, b)
			return
		}
		fmt.Fprint(w, `{"status":true,"error":null,"history":{"slots":[],"noofslots":0}}`)
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/sabnzbd/api", "k3y", Options{Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	slot, found, err := c.HistoryByID(context.Background(), id)
	if err != nil || !found || slot.Storage != "/links/movies/Job" || slot.Bytes != 42 {
		t.Fatalf("slot=%+v found=%v err=%v", slot, found, err)
	}
	if _, found, err := c.HistoryByID(context.Background(), "1f8fad5b-d9cb-469f-a165-70867728950e"); err != nil || found {
		t.Fatal("absence must be reported as not found, not failure")
	}
	var f *Fault
	if _, _, err := c.HistoryByID(context.Background(), "SABnzbd_nzo_x"); !errors.As(err, &f) || f.Kind != Contract {
		t.Fatal("non-UUID receipts are refused before any request")
	}
}

func TestExactHistoryRejectsContradictoryEmptyOrFailedResponse(t *testing.T) {
	for _, body := range []string{
		`{"status":true,"history":{"slots":[],"noofslots":1}}`,
		`{"status":false,"history":{"slots":[],"noofslots":0}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		c, err := New(srv.URL, "fixture-key", Options{})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		_, found, err := c.HistoryByID(t.Context(), "1f8fad5b-d9cb-469f-a165-70867728950e")
		srv.Close()
		var fault *Fault
		if found || !errors.As(err, &fault) || fault.Kind != Contract {
			t.Fatalf("contradictory result treated as consistent: %v %v", found, err)
		}
	}
}
