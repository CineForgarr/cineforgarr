package newznab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func local(t *testing.T, h http.Handler, o Options) (*Client, *httptest.Server) {
	t.Helper()
	s := httptest.NewServer(h)
	c, e := New(s.URL+"/api", "fixture-secret", o)
	if e != nil {
		t.Fatal(e)
	}
	return c, s
}

func TestCapabilitiesAndMovieSearchBoundedXML(t *testing.T) {
	saw := false
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "fixture-secret" {
			t.Errorf("missing key")
		}
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,imdbid,tmdbid"/></searching><categories><category id="2000"><subcat id="2040"/></category></categories></caps>`)
		case "movie":
			saw = true
			if r.URL.Query().Get("tmdbid") != "603" || r.URL.Query().Get("limit") != "4" {
				t.Errorf("unexpected search parameters %v", r.URL.Query())
			}
			fmt.Fprint(w, `<rss><channel><item><title>Example.2024.1080p.WEB-DL</title><guid>release:abc?api_key=fixture-secret</guid><enclosure url="https://indexer.example/dl?apikey=download-secret" length="1234"/><newznab:attr xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/" name="seeders" value="9"/></item></channel></rss>`)
		default:
			http.Error(w, "unexpected", 400)
		}
	}), Options{MaxBodyBytes: 4096, MaxResults: 10})
	defer s.Close()
	caps, e := c.Capabilities(context.Background())
	if e != nil || !caps.MovieSearch || !caps.SupportsParam("tmdbid") || len(caps.Categories) != 2 {
		t.Fatalf("caps=%+v err=%v", caps, e)
	}
	rs, e := c.Search(context.Background(), SearchRequest{IDType: "tmdbid", ID: "603", Limit: 4})
	if e != nil || !saw || len(rs) != 1 || rs[0].SizeBytes != 1234 || rs[0].Attributes["seeders"] != "9" || strings.Contains(rs[0].ID, "release:abc") || !strings.HasPrefix(rs[0].ID, "sha256:") {
		t.Fatalf("results=%+v err=%v saw=%v", rs, e, saw)
	}
	if strings.Contains(rs[0].ID, "download-secret") || strings.Contains(fmt.Sprint(rs[0]), "download-secret") {
		t.Fatal("signed enclosure URL leaked into candidate identity or string output")
	}
}

func TestDuplicateProviderIDsCannotSilentlyOverrideReleaseEvidence(t *testing.T) {
	const item = `<item><title>Fixture.2024.1080p</title><guid>same</guid><enclosure url="https://fixture.invalid/file"/><attr name="tmdbid" value="3"/></item>`
	for _, tc := range []struct {
		name, items string
		malformed   bool
	}{
		{"exact repeat", item + item, false},
		{"identity on second copy", strings.Replace(item, `<attr name="tmdbid" value="3"/>`, "", 1) + item, false},
		{"competing rows", item + strings.Replace(item, `value="3"`, `value="4"`, 1), true},
		{"competing attrs", strings.Replace(item, "</item>", `<attr name="TMDBID" value="4"/></item>`, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, srv := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("t") == "caps" {
					fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="tmdbid"/></searching></caps>`)
					return
				}
				fmt.Fprint(w, "<rss><channel>"+tc.items+"</channel></rss>")
			}), Options{})
			defer srv.Close()
			rows, err := c.SearchMovie(t.Context(), SearchRequest{IDType: "tmdbid", ID: "3", Limit: 5})
			if tc.malformed {
				var fault *Fault
				if !errors.As(err, &fault) || fault.Kind != ErrMalformed {
					t.Fatalf("contradictory result accepted: %+v %v", rows, err)
				}
			} else if err != nil || len(rows) != 1 || rows[0].Attributes["tmdbid"] != "3" {
				t.Fatalf("exact duplicate was not collapsed: %+v %v", rows, err)
			}
		})
	}
}

func TestUnsafeEndpointsAndRedirects(t *testing.T) {
	for _, raw := range []string{"file:///etc/passwd", "http://example.com/api", "http://127.example.com/api", "https://user:pw@example.com/api", "https://example.com/api?token=x", "https://example.com/api#x"} {
		if _, e := New(raw, "k", Options{}); e == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	secret := "fixture-secret"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect target must not be called") }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/"+secret, http.StatusFound)
	}))
	defer redir.Close()
	c, _ := New(redir.URL, "fixture-secret", Options{})
	_, e := c.Capabilities(context.Background())
	if e == nil || strings.Contains(e.Error(), secret) {
		t.Fatalf("redirect error leaks credential or succeeds: %v", e)
	}
}

func TestMapsAuthRateOutageMalformedAndOversize(t *testing.T) {
	tests := []struct {
		status      int
		body, after string
		kind        ErrorKind
	}{{401, "", "", ErrAuth}, {429, "", "17", ErrRate}, {503, "", "", ErrOutage}, {200, "<caps>", "", ErrMalformed},
		{200, `<error code="100" description="fixture-secret"/>`, "", ErrAuth}, {200, `<error code="203"/>`, "", ErrUnsupported},
		{200, `<html/>`, "", ErrMalformed},
		{200, `<error code="500" description="Request limit reached"/>`, "", ErrRate},
		{200, `<error code="501" description="Download limit reached"/>`, "", ErrRate},
		{200, `<error code="900" description="Unknown error"/>`, "", ErrOutage},
		{200, `<error code="910" description="API disabled"/>`, "", ErrUnsupported},
		// "No such item" only means a gone release for a download.
		{200, `<error code="300"/>`, "", ErrMalformed}, {404, "", "", ErrMalformed}}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d_%s_%s", tt.status, tt.kind, tt.body), func(t *testing.T) {
			c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.after != "" {
					w.Header().Set("Retry-After", tt.after)
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}), Options{MaxBodyBytes: 2048})
			defer s.Close()
			_, e := c.Capabilities(context.Background())
			f, ok := e.(*Fault)
			if !ok || f.Kind != tt.kind {
				t.Fatalf("error=%#v want %s", e, tt.kind)
			}
			if strings.Contains(e.Error(), "fixture-secret") {
				t.Fatal("provider error description leaked")
			}
			// In-body quota errors carry no Retry-After; the configured
			// rate cooldown applies instead.
			if tt.kind == ErrRate && f.RetryAfter != map[bool]time.Duration{true: 17 * time.Second}[tt.after != ""] {
				t.Fatalf("retry=%v", f.RetryAfter)
			}
		})
	}
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, strings.Repeat("x", 512)) }), Options{MaxBodyBytes: 100})
	defer s.Close()
	if _, e := c.Capabilities(context.Background()); e == nil || e.(*Fault).Kind != ErrMalformed {
		t.Fatalf("oversize error=%v", e)
	}
}

func TestRejectBadSearchAndUnsafeResultURL(t *testing.T) {
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<rss><channel><item><title>x</title><guid>x</guid><enclosure url="javascript:alert(1)"/></item></channel></rss>`)
	}), Options{})
	defer s.Close()
	if _, e := c.Search(context.Background(), SearchRequest{IDType: "tmdbid", ID: "../../", Limit: 1}); e == nil {
		t.Fatal("accepted invalid ID")
	}
	_, e := c.Search(context.Background(), SearchRequest{IDType: "tmdbid", ID: "123"})
	f, ok := e.(*Fault)
	if !ok || f.Kind != ErrUnsafeURL {
		t.Fatalf("unsafe URL error=%v", e)
	}
}

func TestSearchMovieChecksCapabilitiesFirst(t *testing.T) {
	searches := 0
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><search available="yes" supportedParams="tmdbid"/><movie-search available="yes" supportedParams="imdbid"/></searching></caps>`)
		case "movie":
			searches++
			fmt.Fprint(w, `<rss><channel/></rss>`)
		default:
			http.Error(w, "unexpected", 400)
		}
	}), Options{})
	defer s.Close()
	_, err := c.SearchMovie(context.Background(), SearchRequest{IDType: "tmdbid", ID: "603"})
	f, ok := err.(*Fault)
	if !ok || f.Kind != ErrUnsupported || searches != 0 {
		t.Fatalf("unsupported capabilities should block search: err=%v searches=%d", err, searches)
	}
	_, err = c.SearchMovie(context.Background(), SearchRequest{IDType: "imdbid", ID: "tt1234567"})
	if err != nil || searches != 1 {
		t.Fatalf("supported search err=%v count=%d", err, searches)
	}
}

func TestTVTitleAndIDSearchWithCapabilityLimitsAndPagination(t *testing.T) {
	season, ep := 0, 2
	c, server := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><limits max="2"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching></caps>`)
		case "tvsearch":
			if q.Get("limit") != "2" || q.Get("season") != "0" || q.Get("o") != "xml" {
				t.Errorf("unexpected TV query: %v", q)
			}
			if q.Get("offset") == "0" {
				if q.Get("q") != "Fixture Series" || q.Get("ep") != "2" {
					t.Errorf("unexpected title query: %v", q)
				}
				fmt.Fprint(w, `<rss xmlns:n="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel><n:response offset="0" total="3"/>
					<item><title>Fixture.S00E02</title><guid>stable</guid><enclosure url="https://fixture.invalid/?token=one"/></item>
					<item><title>Fixture.S00E02</title><guid>stable</guid><enclosure url="https://fixture.invalid/?token=two"/></item>
				</channel></rss>`)
			} else {
				if q.Get("offset") != "2" || q.Get("tvdbid") != "42" || q.Get("ep") != "" {
					t.Errorf("unexpected season query: %v", q)
				}
				fmt.Fprint(w, `<rss><channel><response offset="2" total="3"/>
					<item><title>Fixture.S00E02</title><guid>stable</guid><enclosure url="https://fixture.invalid/?token=rotated"/></item>
				</channel></rss>`)
			}
		default:
			t.Errorf("unexpected mode %q", q.Get("t"))
		}
	}), Options{})
	defer server.Close()
	first, err := c.SearchTVPage(context.Background(), SearchRequest{Title: "Fixture Series", Season: &season, Episode: &ep})
	if err != nil || first.NextOffset != 2 || len(first.Results) != 1 {
		t.Fatalf("first page: %+v %v", first, err)
	}
	last, err := c.SearchTVPage(context.Background(), SearchRequest{IDType: "tvdbid", ID: "42", Season: &season, Offset: first.NextOffset})
	if err != nil || last.NextOffset != -1 || len(last.Results) != 1 || last.Results[0].ID != first.Results[0].ID {
		t.Fatalf("last page: %+v %v", last, err)
	}
}

func TestPageRejectsContradictoryOffset(t *testing.T) {
	c, server := local(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<rss><channel><response offset="0" total="1"/></channel></rss>`)
	}), Options{})
	defer server.Close()
	_, err := c.Search(context.Background(), SearchRequest{Title: "Fixture Movie", Offset: 10})
	if f, ok := err.(*Fault); !ok || f.Kind != ErrMalformed {
		t.Fatalf("expected malformed page, got %v", err)
	}
}

func TestRequestContextCancelsRateWait(t *testing.T) {
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `<caps/>`) }), Options{MinInterval: time.Hour})
	defer s.Close()
	if _, e := c.Capabilities(context.Background()); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, e := c.Capabilities(ctx)
	if e == nil {
		t.Fatal("expected cancellation")
	}
}

func TestSecretOnlyLivesInQueryAndNeverErrorText(t *testing.T) {
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }), Options{})
	defer s.Close()
	_, e := c.Capabilities(context.Background())
	if strings.Contains(fmt.Sprint(e), url.QueryEscape("fixture-secret")) {
		t.Fatal("credential in error")
	}
}

func TestFetchIDAndNZBDownloadAreBoundedAndCredentialFree(t *testing.T) {
	for guid, want := range map[string]string{
		"abc123":                                     "abc123",
		"https://indexer.example/details/9f8e7d":     "9f8e7d",
		"https://indexer.example/details/x?apikey=s": "",
		"release:abc?api_key=secret":                 "",
	} {
		if got := fetchID(guid, ""); got != want {
			t.Errorf("fetchID(%q)=%q want %q", guid, got, want)
		}
	}
	if fetchID("https://indexer.example/x?token=1", "plain-id_1") != "plain-id_1" {
		t.Fatal("guid attribute should win")
	}
	gets := 0
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("t") != "get" {
			http.Error(w, "unexpected", 400)
			return
		}
		gets++
		switch q.Get("id") {
		case "good":
			fmt.Fprint(w, `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="x"/></nzb>`)
		case "html":
			fmt.Fprint(w, `<html><body>login</body></html>`)
		case "err":
			fmt.Fprint(w, `<error code="100" description="Incorrect user credentials"/>`)
		case "big":
			fmt.Fprint(w, "<nzb>"+strings.Repeat("x", 600)+"</nzb>")
		case "removed":
			fmt.Fprint(w, `<error code="300" description="No such item"/>`)
		case "missing":
			w.WriteHeader(http.StatusNotFound)
		case "quota":
			fmt.Fprint(w, `<error code="501" description="Download limit reached"/>`)
		}
	}), Options{})
	defer s.Close()
	body, err := c.FetchNZB(context.Background(), "good", 512)
	if err != nil || !strings.Contains(string(body), "<nzb") {
		t.Fatalf("body=%q err=%v", body, err)
	}
	for id, kind := range map[string]ErrorKind{"html": ErrMalformed, "err": ErrAuth, "big": ErrMalformed,
		"removed": ErrReleaseGone, "missing": ErrReleaseGone, "quota": ErrRate} {
		_, err := c.FetchNZB(context.Background(), id, 512)
		if f, ok := err.(*Fault); !ok || f.Kind != kind {
			t.Errorf("%s: err=%v want %s", id, err, kind)
		}
	}
	if _, err := c.FetchNZB(context.Background(), "../x?apikey=1", 512); err == nil || gets != 7 {
		t.Fatalf("unsafe identifier must be refused before any request (gets=%d)", gets)
	}
}

// Live defect (Assignment VIII): NZBGeek advertises movie-search params
// q,imdbid,genre — no tmdbid. A tmdbid search must fall back to the title's
// IMDb ID (numeric, without "tt") instead of silently skipping the indexer.
func TestTMDBSearchFallsBackToIMDbOnImdbOnlyIndexer(t *testing.T) {
	var got url.Values
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,imdbid,genre"/></searching></caps>`)
		case "movie":
			got = r.URL.Query()
			fmt.Fprint(w, `<rss><channel><item><title>Sintel.2010.720p.BluRay.x264</title><guid>abc</guid><enclosure url="https://indexer.example/get" length="145111000"/></item></channel></rss>`)
		}
	}), Options{})
	defer s.Close()
	page, err := c.SearchMoviePage(context.Background(), SearchRequest{IDType: "tmdbid", ID: "45745", FallbackIMDb: "tt1727587"})
	if err != nil || len(page.Results) != 1 || got.Get("imdbid") != "1727587" || got.Has("tmdbid") {
		t.Fatalf("fallback search: page=%+v err=%v query=%v", page, err, got)
	}
	if _, err := c.SearchMoviePage(context.Background(), SearchRequest{IDType: "tmdbid", ID: "45745"}); err == nil {
		t.Fatal("without an IMDb ID the unsupported tmdbid search must still be refused")
	}
}

// One removed item says nothing about the indexer: it must not cool the
// indexer down, unlike quota exhaustion or an outage.
func TestReleaseGoneDoesNotCoolDownTheIndexer(t *testing.T) {
	if outcome, cooldown := diagnostic(&Fault{Kind: ErrReleaseGone}); outcome != string(ErrReleaseGone) || cooldown != 0 {
		t.Fatalf("release gone: %s %v", outcome, cooldown)
	}
	if _, cooldown := diagnostic(&Fault{Kind: ErrRate}); cooldown <= 0 {
		t.Fatal("quota exhaustion must cool the indexer down")
	}
}
