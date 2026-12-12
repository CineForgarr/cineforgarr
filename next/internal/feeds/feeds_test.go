package feeds_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func TestParseListURL(t *testing.T) {
	cases := []struct {
		in        string
		provider  string
		supported bool
		kind      discovery.FeedKind
		list      string
		user      string
	}{
		{"https://www.themoviedb.org/list/8251-best-of", "tmdb", true, discovery.FeedTMDBList, "8251", ""},
		{"https://themoviedb.org/list/12345/", "tmdb", true, discovery.FeedTMDBList, "12345", ""},
		{"https://trakt.tv/users/sean/lists/star-wars-in-order", "trakt", true, discovery.FeedTraktList, "star-wars-in-order", "sean"},
		{"https://trakt.tv/lists/1234567", "trakt", true, discovery.FeedTraktList, "1234567", ""},
		{"https://trakt.tv/users/sean/watchlist", "trakt", false, "", "", ""},
		{"https://mdblist.com/lists/linaspurinis/top-watched-movies-of-the-week", "mdblist", true, discovery.FeedMDBList, "top-watched-movies-of-the-week", "linaspurinis"},
		{"https://www.imdb.com/list/ls055592025/", "imdb", false, "", "", ""},
		{"https://www.imdb.com/chart/top", "imdb", false, "", "", ""},
		{"https://simkl.com/5/list/whatever", "simkl", false, "", "", ""},
	}
	for _, c := range cases {
		p, err := feeds.ParseListURL(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if p.Provider != c.provider || p.Supported != c.supported || p.Kind != c.kind || p.Params.ListID != c.list || p.Params.User != c.user {
			t.Fatalf("%s: %+v", c.in, p)
		}
		if !c.supported && p.Reason == "" {
			t.Fatalf("%s: unsupported without a reason", c.in)
		}
	}
	for _, bad := range []string{"", "http://www.themoviedb.org/list/1", "https://user:pw@trakt.tv/lists/1", "https://trakt.tv:8443/lists/1",
		"https://evil.example/list/1", "https://www.themoviedb.org/movie/550", "javascript:alert(1)", "https://trakt.tv/users/a/lists/../../x",
		"https://www.themoviedb.org/list/" + strings.Repeat("9", 400)} {
		if p, err := feeds.ParseListURL(bad); err == nil {
			t.Fatalf("%q accepted: %+v", bad, p)
		}
	}
}

func TestTraktChartsAndListsFollowTheV2Contract(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("trakt-api-version") != "2" || r.Header.Get("trakt-api-key") != "abcdef0123456789abcdef" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("X-Pagination-Page-Count", "3")
		switch r.URL.Path {
		case "/movies/popular":
			fmt.Fprint(w, `[{"title":"Flat","year":2020,"ids":{"trakt":1,"tmdb":550,"imdb":"tt0137523"}}]`)
		case "/movies/trending":
			fmt.Fprint(w, `[{"watchers":9,"movie":{"title":"Wrapped","year":2021,"ids":{"tmdb":551}}},{"watchers":1,"movie":{"title":"NoTMDB","ids":{"trakt":7}}}]`)
		case "/users/sean/lists/picks/items/show":
			fmt.Fprint(w, `[{"type":"show","show":{"title":"A Show","year":2019,"ids":{"tmdb":1399,"tvdb":121361}}},{"type":"movie","movie":{"title":"Other kind","ids":{"tmdb":9}}}]`)
		case "/lists/77/items/movie":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	if _, err := feeds.NewTrakt(srv.URL, "short", srv.Client()); err == nil {
		t.Fatal("malformed client ID accepted")
	}
	tr, err := feeds.NewTrakt(srv.URL, "abcdef0123456789abcdef", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(tr), "abcdef") {
		t.Fatal("client ID printed")
	}
	ctx := context.Background()
	got, more, err := tr.Page(ctx, discovery.Feed{Kind: discovery.FeedTraktChart, Media: discovery.Movie, Params: discovery.FeedParams{Chart: "popular"}}, 1, 20)
	if err != nil || !more || len(got) != 1 || got[0].TMDBID != 550 || got[0].IMDbID != "tt0137523" {
		t.Fatalf("popular %+v more=%v err=%v", got, more, err)
	}
	got, _, err = tr.Page(ctx, discovery.Feed{Kind: discovery.FeedTraktChart, Media: discovery.Movie, Params: discovery.FeedParams{Chart: "trending"}}, 3, 20)
	if err != nil || len(got) != 2 || got[0].TMDBID != 551 || got[1].TMDBID != 0 {
		t.Fatalf("trending %+v err=%v", got, err)
	}
	got, _, err = tr.Page(ctx, discovery.Feed{Kind: discovery.FeedTraktList, Media: discovery.Series, Params: discovery.FeedParams{User: "sean", ListID: "picks"}}, 1, 20)
	if err != nil || len(got) != 1 || got[0].TMDBID != 1399 || got[0].Media != discovery.Series {
		t.Fatalf("list %+v err=%v", got, err)
	}
	if _, _, err := tr.Page(ctx, discovery.Feed{Kind: discovery.FeedTraktList, Media: discovery.Movie, Params: discovery.FeedParams{ListID: "77"}}, 1, 20); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("missing list err=%v", err)
	}
	if !strings.HasSuffix(paths[0], "?limit=20&page=1") {
		t.Fatalf("query %q", paths[0])
	}
}

func TestSimklTrendingReadsTheCDNFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/discover/trending/tv/week_100.json" || r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `[{"title":"Show","year":2024,"ids":{"simkl_id":1,"tmdb":"1399","imdb":"tt0944947"}},{"title":"Num","year":"2023","ids":{"tmdb":42}},{"title":"None","ids":{}}]`)
	}))
	defer srv.Close()
	s, err := feeds.NewSimkl(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Trending(context.Background(), discovery.Series, "week")
	if err != nil || len(got) != 3 || got[0].TMDBID != 1399 || got[1].TMDBID != 42 || got[1].Year != 2023 || got[2].TMDBID != 0 {
		t.Fatalf("%+v err=%v", got, err)
	}
	if _, err := s.Trending(context.Background(), discovery.Series, "year"); err == nil {
		t.Fatal("unknown window accepted")
	}
}

// The live trending files (observed 2026-12-09) have no "year": the date
// is MM/DD/YYYY and ratings are nested per site.
func TestSimklTrendingReadsTheLiveShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"title":"Clayface","release_date":"10/19/2026","original_language":"en","genres":["Horror","Science Fiction","Thriller","Podcast"],
"ratings":{"simkl":{"rating":7.68,"votes":655},"imdb":{"rating":7.4,"votes":70409}},"poster":"19/19875781f174a4c8f5","rank":3503,
"ids":{"simkl_id":2659297,"slug":"clayface","imdb":"tt34890576","tmdb":"1400940","tvdb":"362550"}},
{"title":"Only IMDb","release_date":"2021-08-31","ratings":{"imdb":{"rating":8,"votes":209510}},"ids":{"tmdb":"107113"}},
{"title":"Bad date","release_date":"soon","ratings":{"simkl":{"rating":42,"votes":1}},"ids":{"tmdb":"5"}}]`)
	}))
	defer srv.Close()
	s, err := feeds.NewSimkl(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Trending(context.Background(), discovery.Movie, "today")
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v err=%v", got, err)
	}
	c := got[0]
	if c.TMDBID != 1400940 || c.IMDbID != "tt34890576" || c.Year != 2026 || c.ReleaseDate != "2026-10-19" ||
		c.Rating != 7.68 || c.Votes != 655 || c.Language != "en" || strings.Join(c.Genres, ",") != "Horror,Science Fiction,Thriller" || c.Poster != "" {
		t.Fatalf("live-shape row parsed as %+v", c)
	}
	if got[1].Year != 2021 || got[1].Rating != 8 || got[1].Votes != 209510 {
		t.Fatalf("IMDb rating fallback: %+v", got[1])
	}
	if got[2].Year != 0 || got[2].Rating != 0 || got[2].Validate() != nil {
		t.Fatalf("out-of-range values must be dropped, not trusted: %+v", got[2])
	}
}

func TestPosterPathsAreValidated(t *testing.T) {
	for p, ok := range map[string]bool{"/kqjL17yufvn9OVLyXYpvtyrFfak.jpg": true, "/a_b-c1.png": true, "": false,
		"https://evil.example/x.jpg": false, "/../x.jpg": false, "/x.svg": false, "//host/xyz1.jpg": false} {
		if (discovery.PosterPath(p) != "") != ok {
			t.Fatalf("PosterPath(%q) accepted=%v", p, !ok)
		}
	}
	c := discovery.Candidate{Media: discovery.Movie, TMDBID: 1, Title: "T", Poster: "javascript:alert(1)"}
	if c.Validate() == nil {
		t.Fatal("candidate with an unsafe poster accepted")
	}
}

func simulated(t *testing.T) *feeds.Runtime {
	t.Helper()
	c, err := operatorflow.SimulatedTMDBClient()
	if err != nil {
		t.Fatal(err)
	}
	return &feeds.Runtime{TMDB: c, TMDBSimulated: true}
}

func TestRuntimeStatesNeverPretend(t *testing.T) {
	var none *feeds.Runtime
	states := map[string]feeds.State{}
	for _, p := range none.Providers() {
		states[p.Key] = p.State
		if p.Reason == "" || p.Docs == "" {
			t.Fatalf("provider %s without reason/docs", p.Key)
		}
	}
	want := map[string]feeds.State{"tmdb": feeds.NeedsConnection, "curator": feeds.NeedsConnection, "trakt": feeds.NeedsConnection,
		"simkl": feeds.NeedsConnection, "mdblist": feeds.NeedsConnection, "imdb": feeds.Unsupported}
	for k, v := range want {
		if states[k] != v {
			t.Fatalf("%s state %s, want %s", k, states[k], v)
		}
	}
	// A feed that cannot run reports why instead of returning nothing.
	src := none.Sources([]discovery.Feed{{Key: "x", Kind: discovery.FeedTMDBTrending, Media: discovery.Movie, Enabled: true, MaxItems: 20, Params: discovery.FeedParams{Window: "week"}}})
	if _, _, err := src[0].Fetch(context.Background(), 0); err == nil || !strings.Contains(err.Error(), "Connect TMDB") {
		t.Fatalf("err=%v", err)
	}
	rt := simulated(t)
	for _, p := range rt.Providers() {
		if p.Key == "tmdb" && p.State != feeds.Simulated {
			t.Fatalf("simulated TMDB reported as %s", p.State)
		}
	}
}

func TestSimulatedFeedsRunTheRealTMDBAdapter(t *testing.T) {
	rt := simulated(t)
	ctx := context.Background()
	for _, o := range feeds.FeedOptions() {
		if o.Provider != "tmdb" {
			continue
		}
		f := discovery.Feed{Key: o.Key, Kind: o.Kind, Media: o.Media, Params: o.Params, Enabled: true, MaxItems: 40}
		items, err := rt.Preview(ctx, f, 50)
		if err != nil {
			t.Fatalf("%s: %v", o.Key, err)
		}
		if o.Key != "tmdb-upcoming-movies" && len(items) == 0 {
			t.Fatalf("%s returned nothing", o.Key)
		}
		for _, c := range items {
			if c.Validate() != nil || c.Media != o.Media {
				t.Fatalf("%s invalid candidate %+v", o.Key, c)
			}
		}
	}
	views, err := rt.ServiceAvailability(ctx, "GB")
	if err != nil {
		t.Fatal(err)
	}
	avail := map[string]bool{}
	for _, v := range views {
		avail[v.Key] = v.Movies
	}
	if !avail["netflix"] || !avail["britbox"] || avail["hulu"] || avail["peacock"] {
		t.Fatalf("GB availability %+v", avail)
	}
	if _, err := rt.ResolveService(ctx, "hulu", "GB", "movie"); err != feeds.ErrNotInRegion {
		t.Fatalf("hulu in GB err=%v", err)
	}
	svc := discovery.Feed{Key: "svc", Kind: discovery.FeedService, Media: discovery.Movie, Enabled: true, MaxItems: 200, Params: discovery.FeedParams{Service: "netflix", Region: "US"}}
	got, err := rt.Preview(ctx, svc, 100)
	if err != nil || len(got) == 0 || len(got) >= 50 {
		t.Fatalf("netflix US: %d items err=%v", len(got), err)
	}
	curator := discovery.Feed{Key: "c", Kind: discovery.FeedCurator, Media: discovery.Movie, Enabled: true, MaxItems: 60, Params: discovery.FeedParams{Collection: "family-night"}}
	fam, err := rt.Preview(ctx, curator, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range fam {
		for _, g := range c.Genres {
			if g == "horror" {
				t.Fatalf("horror in family night: %+v", c)
			}
		}
	}
	list := discovery.Feed{Key: "l", Kind: discovery.FeedTMDBList, Media: discovery.Series, Enabled: true, MaxItems: 60, Params: discovery.FeedParams{ListID: fmt.Sprint(operatorflow.SimulatedTMDBList)}}
	if items, err := rt.Preview(ctx, list, 100); err != nil || len(items) == 0 {
		t.Fatalf("list: %d err=%v", len(items), err)
	}
}

func TestFeedReadsStopAtMaxItems(t *testing.T) {
	rt := simulated(t)
	f := discovery.Feed{Key: "t", Kind: discovery.FeedTMDBChart, Media: discovery.Movie, Enabled: true, MaxItems: 25, Params: discovery.FeedParams{Chart: "popular"}}
	src := rt.Sources([]discovery.Feed{f, {Key: "off", Kind: discovery.FeedTMDBChart, Media: discovery.Movie, MaxItems: 20, Params: discovery.FeedParams{Chart: "popular"}}})
	if len(src) != 1 {
		t.Fatalf("disabled feed produced a source")
	}
	total := 0
	for page := 0; ; page++ {
		items, more, err := src[0].Fetch(context.Background(), page)
		if err != nil {
			t.Fatal(err)
		}
		total += len(items)
		if !more {
			break
		}
	}
	if total != 25 {
		t.Fatalf("read %d items, want 25", total)
	}
	if pl, ok := src[0].(discovery.PageLimiter); !ok || pl.PageLimit() != 2 {
		t.Fatal("feed source does not bound its pages")
	}
}

func TestCuratorSearch(t *testing.T) {
	if got := feeds.Collections("family", ""); len(got) == 0 || got[0].Key != "family-night" {
		t.Fatalf("family search %+v", got)
	}
	for _, c := range feeds.Collections("", discovery.Series) {
		if c.Media != discovery.Series {
			t.Fatalf("media filter leaked %s", c.Key)
		}
	}
	for _, c := range feeds.Collections("", "") {
		if _, err := c.Query(time.Now()).Values(map[discovery.Media]string{discovery.Movie: "movie", discovery.Series: "tv"}[c.Media]); err != nil {
			t.Fatalf("%s query invalid: %v", c.Key, err)
		}
		if c.Explain == "" {
			t.Fatalf("%s has no explanation", c.Key)
		}
	}
}

// MDBList contract from its OpenAPI schema (api.mdblist.com/schema): the key
// is the apikey query parameter, items split into movies and shows with
// ids.tmdb. One request per sync, and no error ever carries the key.
func TestMDBListReadsPublicListItems(t *testing.T) {
	const key = "abcdefghijklmnopqrstu1234"
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if r.Method != http.MethodGet || q.Get("apikey") != key || q.Get("limit") != "40" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/lists/linaspurinis/top-watched/items":
			if q.Get("mediatype") != "movie" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"movies":[{"id":917496,"rank":1,"adult":0,"title":"Beetlejuice Beetlejuice","imdb_id":"tt2049403","ids":{"mdblist":"m917496","imdb":"tt2049403","tmdb":917496,"tvdb":null},"language":"en","mediatype":"movie","release_year":2024},
{"id":2,"adult":1,"title":"Hidden","ids":{"tmdb":2}}],"shows":[],"pagination":{"has_more":false}}`)
		case "/lists/2194/items":
			fmt.Fprint(w, `{"movies":[],"shows":[{"id":288672,"title":"Pride and Prejudice","imdb_id":"tt36475261","tvdb_id":462458,"ids":{"mdblist":"3xzbj","imdb":"tt36475261","tmdb":288672,"tvdb":462458},"mediatype":"show","release_year":2026}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	m, err := feeds.NewMDBList(srv.URL, key, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v", m, m), key) {
		t.Fatal("client formatting reveals the key")
	}
	movie := discovery.Feed{Kind: discovery.FeedMDBList, Media: discovery.Movie, Params: discovery.FeedParams{User: "linaspurinis", ListID: "top-watched"}}
	got, err := m.ListItems(context.Background(), movie, 40)
	if err != nil || len(got) != 1 || got[0].TMDBID != 917496 || got[0].IMDbID != "tt2049403" || got[0].Year != 2024 || got[0].Language != "en" {
		t.Fatalf("movies %+v err=%v", got, err)
	}
	show := discovery.Feed{Kind: discovery.FeedMDBList, Media: discovery.Series, Params: discovery.FeedParams{ListID: "2194"}}
	got, err = m.ListItems(context.Background(), show, 40)
	if err != nil || len(got) != 1 || got[0].TMDBID != 288672 || got[0].TVDBID != 462458 || got[0].Media != discovery.Series {
		t.Fatalf("shows %+v err=%v", got, err)
	}
	missing := discovery.Feed{Kind: discovery.FeedMDBList, Media: discovery.Movie, Params: discovery.FeedParams{User: "x", ListID: "gone"}}
	if _, err := m.ListItems(context.Background(), missing, 40); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("404: %v", err)
	}
	bad, _ := feeds.NewMDBList(srv.URL, "zzzzzzzzzzzzzzzzzzzzzzzzz", srv.Client())
	if _, err := bad.ListItems(context.Background(), movie, 40); err == nil || strings.Contains(err.Error(), "zzzz") || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("401: %v", err)
	}
	closed, _ := feeds.NewMDBList("http://127.0.0.1:1", key, &http.Client{})
	if _, err := closed.ListItems(context.Background(), movie, 40); err == nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "apikey") {
		t.Fatalf("transport error must not include the URL: %v", err)
	}
	// Through the runtime: one request per sync whatever MaxItems is.
	rt := &feeds.Runtime{MDBList: m}
	f := movie
	f.Key, f.Enabled, f.MaxItems, f.Label, f.Origin = "mdb-top", true, 40, "Top", "url"
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	before := calls
	src := rt.Sources([]discovery.Feed{f})[0]
	items, more, err := src.Fetch(context.Background(), 0)
	if err != nil || len(items) != 1 || more {
		t.Fatalf("runtime fetch %+v more=%v err=%v", items, more, err)
	}
	if items, _, _ := src.Fetch(context.Background(), 1); items != nil || calls != before+1 {
		t.Fatalf("second page made a request (calls %d)", calls-before)
	}
	for _, bad := range []discovery.FeedParams{{ListID: "slug-without-user"}, {User: "a"}, {User: "../x", ListID: "y"}} {
		g := f
		g.Params = bad
		if g.Validate() == nil {
			t.Fatalf("invalid MDBList params accepted: %+v", bad)
		}
	}
}
