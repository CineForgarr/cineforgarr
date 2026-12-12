package egress

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestCheckRequiresAllowlistAndPrivateHTTPOptIn(t *testing.T) {
	p, err := New([]Host{{Name: "indexer.example"}, {Name: "infinidysk", Port: 8080, PrivateHTTP: true}})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]error{
		"https://indexer.example/api":     nil,
		"https://INDEXER.example./api":    nil,
		"http://indexer.example/api":      ErrPlainHTTP,
		"https://other.example/api":       ErrNotAllowed,
		"http://infinidysk:8080/sabnzbd":  nil,
		"http://infinidysk:9090/sabnzbd":  ErrNotAllowed,
		"https://user:pw@indexer.example": ErrNotAllowed,
		"ftp://indexer.example/":          ErrNotAllowed,
	}
	for in, want := range cases {
		if got := p.Check(in); !errors.Is(got, want) && !(got == nil && want == nil) {
			t.Errorf("Check(%q) = %v, want %v", in, got, want)
		}
	}
	if !p.AllowsPlainHTTP("http://infinidysk:8080/x") || p.AllowsPlainHTTP("http://indexer.example/x") {
		t.Fatal("plain HTTP opt-in must follow the entry")
	}
	if _, err := New([]Host{{Name: "169.254.169.254"}}); err == nil {
		t.Fatal("metadata address must not be allowlisted")
	}
}

func TestDialRefusesForbiddenAndRebindingAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://evil.example/", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	p, err := New([]Host{{Name: "lan.test", Port: port, PrivateHTTP: true}, {Name: "public.test", Port: port, PrivateHTTP: true}, {Name: "meta.test", Port: port}})
	if err != nil {
		t.Fatal(err)
	}
	p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "lan.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		case "public.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		default:
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
	}
	c := p.Client(2 * time.Second)
	resp, err := c.Get("http://lan.test:" + u.Port() + "/")
	if err != nil {
		t.Fatalf("private HTTP destination should be reachable: %v", err)
	}
	resp.Body.Close()
	resp, err = c.Get("http://lan.test:" + u.Port() + "/redirect")
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("redirects must not be followed: %v %v", resp, err)
	}
	resp.Body.Close()
	if _, err := c.Get("http://public.test:" + u.Port() + "/"); !errors.Is(err, ErrPlainHTTP) {
		t.Fatalf("plain HTTP to a public address must be refused, got %v", err)
	}
	if _, err := c.Get("https://meta.test:" + u.Port() + "/"); !errors.Is(err, ErrForbiddenIP) {
		t.Fatalf("link-local metadata must be refused, got %v", err)
	}
	if _, err := c.Get("http://127.0.0.1:" + u.Port() + "/"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("unlisted literal must be refused, got %v", err)
	}
}
