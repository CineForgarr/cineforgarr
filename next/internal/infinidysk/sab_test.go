package infinidysk

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const fixtureNZB = `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><head/><file subject="fixture"/></nzb>`
const fixtureKey = "f00ba412-abcd-4abc-9abc-0123456789ab"

func client(t *testing.T, h http.Handler, o Options) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	c, e := New(srv.URL+"/sab/api", "fixture-secret", o)
	if e != nil {
		t.Fatal(e)
	}
	return c, srv
}

func TestAddFileBoundedMultipartAndReceipt(t *testing.T) {
	c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Query().Get("mode") != "addfile" || r.URL.Query().Get("apikey") != "fixture-secret" {
			t.Errorf("bad SAB request %s %v", r.Method, r.URL.Query())
		}
		if e := r.ParseMultipartForm(1 << 20); e != nil {
			t.Errorf("multipart parse: %v", e)
			return
		}
		f, h, e := r.FormFile("name")
		if e != nil {
			t.Errorf("form field name: %v", e)
			return
		}
		defer f.Close()
		if h.Filename != "cf-"+fixtureKey+".nzb" {
			t.Errorf("filename=%q", h.Filename)
		}
		b, _ := io.ReadAll(f)
		if string(b) != fixtureNZB {
			t.Errorf("NZB bytes differ")
		}
		fmt.Fprint(w, `{"status":true,"nzo_ids":["SABnzbd_nzo_fixture-1"]}`)
	}), Options{MaxNZBBytes: 4096})
	defer s.Close()
	r, e := c.AddFile(context.Background(), fixtureKey, []byte(fixtureNZB))
	if e != nil || r.ID != "SABnzbd_nzo_fixture-1" || r.Filename != "cf-"+fixtureKey+".nzb" {
		t.Fatalf("receipt=%+v err=%v", r, e)
	}
}

func TestAddFileRejectsBadKeyAndOversize(t *testing.T) {
	c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("invalid upload should not issue request") }), Options{MaxNZBBytes: 32})
	defer s.Close()
	if _, e := c.AddFile(context.Background(), "../../unsafe", []byte("x")); e == nil {
		t.Fatal("accepted unsafe filename")
	}
	if _, e := c.AddFile(context.Background(), fixtureKey, []byte(strings.Repeat("x", 33))); e == nil {
		t.Fatal("accepted oversized NZB")
	}
}

func TestLostAddfileResponseIsUncertainAndNotRetried(t *testing.T) {
	var calls atomic.Int32
	c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		conn, _, e := w.(http.Hijacker).Hijack()
		if e == nil {
			_ = conn.Close()
		}
	}), Options{})
	defer s.Close()
	_, e := c.AddFile(context.Background(), fixtureKey, []byte(fixtureNZB))
	f, ok := e.(*Fault)
	if n := calls.Load(); !ok || f.Kind != UncertainWrite || n != 1 {
		t.Fatalf("error=%v calls=%d", e, n)
	}
}

func TestFindExactQueueAndHistoryReceipt(t *testing.T) {
	c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "fixture-secret" {
			t.Error("key missing")
		}
		switch r.URL.Query().Get("mode") {
		case "queue":
			if r.URL.Query().Get("search") != "cf-"+fixtureKey || r.URL.Query().Get("limit") != "100" {
				t.Error("queue query is not scoped and bounded")
			}
			fmt.Fprint(w, `{"queue":{"noofslots":2,"slots":[{"nzo_id":"q1","filename":"other.nzb"},{"nzo_id":"q2","filename":"cf-`+fixtureKey+`"}]}}`)
		case "history":
			if r.URL.Query().Get("pageSize") != "100" {
				t.Error("history pageSize missing")
			}
			fmt.Fprint(w, `{"history":{"noofslots":2,"slots":[{"nzo_id":"q2","nzb_name":"cf-`+fixtureKey+`.nzb"},{"nzo_id":"old","nzb_name":"cf-not-this.nzb","filename":"cf-`+fixtureKey+`.nzb"}]}}`)
		default:
			t.Errorf("unexpected mode")
		}
	}), Options{})
	defer s.Close()
	r, e := c.Find(context.Background(), fixtureKey)
	if e != nil || len(r) != 1 || r[0].ID != "q2" {
		t.Fatalf("receipts=%+v err=%v", r, e)
	}
}

func TestFindQuarantinesTruncatedViewEvenWithOneVisibleMatch(t *testing.T) {
	c, server := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("mode") {
		case "queue":
			fmt.Fprint(w, `{"queue":{"noofslots":0,"slots":[]}}`)
		case "history":
			fmt.Fprint(w, `{"history":{"noofslots":2,"slots":[{"nzo_id":"visible","nzb_name":"cf-`+fixtureKey+`.nzb"}]}}`)
		}
	}), Options{MaxHistoryItems: 1})
	defer server.Close()
	rs, err := c.Find(context.Background(), fixtureKey)
	if f, ok := err.(*Fault); len(rs) != 0 || !ok || f.Kind != Contract {
		t.Fatalf("truncated history supplied receipt: %v %v", rs, err)
	}
}

func TestAddFileMissingOrContradictoryStatusIsUncertain(t *testing.T) {
	for _, payload := range []string{`{}`, `{"nzo_ids":["present"]}`, `{"status":false,"nzo_ids":["present"]}`, `{"status":true,"error":"conflict","nzo_ids":["present"]}`} {
		t.Run(payload, func(t *testing.T) {
			c, server := client(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, payload)
			}), Options{})
			defer server.Close()
			_, err := c.AddFile(context.Background(), fixtureKey, []byte(fixtureNZB))
			if f, ok := err.(*Fault); !ok || f.Kind != UncertainWrite {
				t.Fatalf("expected ambiguous response, got %v", err)
			}
		})
	}
}

func TestFindDuplicateExactFilenameIsAmbiguous(t *testing.T) {
	c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := r.URL.Query().Get("mode")
		fmt.Fprintf(w, `{"%s":{"slots":[{"nzo_id":"%s","filename":"cf-%s.nzb"}]}}`, mode, mode, fixtureKey)
	}), Options{})
	defer s.Close()
	r, e := c.Find(context.Background(), fixtureKey)
	if e != nil || len(r) != 2 {
		t.Fatalf("ambiguous receipts=%+v err=%v", r, e)
	}
}

func TestSABAuthRateAndResponseLimits(t *testing.T) {
	for _, tc := range []struct {
		status int
		kind   ErrorKind
	}{{401, Auth}, {429, RateLimit}, {503, UncertainWrite}} {
		t.Run(string(tc.kind), func(t *testing.T) {
			c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status) }), Options{})
			defer s.Close()
			_, e := c.AddFile(context.Background(), fixtureKey, []byte(fixtureNZB))
			f, ok := e.(*Fault)
			if !ok || f.Kind != tc.kind {
				t.Fatalf("error=%v", e)
			}
		})
	}
	c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, strings.Repeat("x", 300)) }), Options{MaxResponseBytes: 100})
	defer s.Close()
	_, e := c.AddFile(context.Background(), fixtureKey, []byte(fixtureNZB))
	f, ok := e.(*Fault)
	if !ok || f.Kind != UncertainWrite {
		t.Fatalf("oversized mutation response must be uncertain, got %v", e)
	}
}

func TestSystemicContractFaultIsNotIndividualReleaseFailure(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   ErrorKind
	}{{400, "bad request", Contract}, {422, "unprocessable", Rejected}, {200, `{"status":false,"error":"rejected"}`, Contract}} {
		c, s := client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }), Options{})
		_, err := c.AddFile(context.Background(), fixtureKey, []byte(fixtureNZB))
		s.Close()
		f, ok := err.(*Fault)
		if !ok || f.Kind != tc.want {
			t.Fatalf("status=%d got=%v want=%s", tc.status, err, tc.want)
		}
	}
}

func TestEndpointAndRedirectSafety(t *testing.T) {
	for _, u := range []string{"file:///tmp/x", "http://example.test/api", "https://u:p@host/api", "https://host/api?apikey=leak"} {
		if _, e := New(u, "k", Options{}); e == nil {
			t.Errorf("accepted %s", u)
		}
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect target called") }))
	defer target.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer src.Close()
	c, _ := New(src.URL, "fixture-secret", Options{})
	_, e := c.Find(context.Background(), fixtureKey)
	f, ok := e.(*Fault)
	if !ok || f.Kind != Contract {
		t.Fatalf("redirect result %v", e)
	}
}
