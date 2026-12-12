package operatorflow

import (
	"bytes"
	"encoding/json"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// The TMDB simulator answers the TMDB v3 feed endpoints (trending, charts,
// discover, lists, watch providers) with the fictional showcase catalog, so
// an isolated demo exercises the real TMDB adapter without a network or a
// token. It runs in-process: the client's transport calls the handler
// directly, so nothing listens on a port and nothing leaves the process.
// Ratings, genres and streaming availability are invented and stable.
// The operator wires it only with the showcase catalog on, so every title it
// names is one the fixture runtime can add.

// SimulatedTMDBEndpoint is the fictional origin the simulated client uses.
const SimulatedTMDBEndpoint = "http://tmdb.simulated.invalid"

// SimulatedTMDBList is the one public list the simulator serves.
const SimulatedTMDBList = 8100001

// simulatedProviders are the services the simulator lists per region. The
// IDs are the simulator's own; real IDs are always resolved from TMDB.
var simulatedProviders = []struct {
	id      int64
	name    string
	regions string // "" means every region
}{
	{9101, "Netflix", ""}, {9102, "Amazon Prime Video", ""}, {9103, "Disney Plus", ""},
	{9104, "Max", "US"}, {9105, "Hulu", "US"}, {9106, "Apple TV Plus", ""},
	{9107, "Paramount Plus", "US GB CA AU"}, {9108, "Peacock Premium", "US"},
	{9109, "Crunchyroll", ""}, {9110, "MUBI", "US GB DE FR"}, {9111, "BritBox", "GB CA AU"},
}

func simHash(parts ...string) uint32 {
	h := fnv.New32a()
	for _, p := range parts {
		io.WriteString(h, p)
		h.Write([]byte{0})
	}
	return h.Sum32()
}

type simTitle struct {
	id         int64
	media      string
	title      string
	date       string
	rating     float64
	votes      int
	popularity float64
	genres     []int
	age        int
}

var simMovieGenres = [][]int{{18}, {35}, {878}, {16, 10751}, {80, 53}, {27}, {10752, 18}, {14, 12}, {28, 12}, {99}, {10749, 35}, {9648, 53}}
var simTVGenres = [][]int{{18}, {35}, {10765}, {80, 18}, {10762, 16}, {99}, {10759}, {9648}}

func simCatalog(media string) []simTitle {
	var out []simTitle
	if media == "movie" {
		for i, m := range showcaseMovies {
			id := showcaseMovieBase + int64(i) + 1
			h := simHash("movie", m.title)
			out = append(out, simTitle{id: id, media: "movie", title: m.title, date: m.released().Format(time.DateOnly), age: m.age,
				rating: 5.8 + float64(h%32)/10, votes: 150 + int(h%4000), popularity: float64(h%900) / 10,
				genres: simMovieGenres[int(h>>8)%len(simMovieGenres)]})
		}
		return out
	}
	for i, s := range showcaseSeriesList {
		id := showcaseSeriesBase + int64(i) + 1
		h := simHash("tv", s.title)
		out = append(out, simTitle{id: id, media: "tv", title: s.title, date: showcaseDay.AddDate(0, 0, -s.firstAir).Format(time.DateOnly), age: s.firstAir,
			rating: 6.2 + float64(h%28)/10, votes: 120 + int(h%3000), popularity: float64(h%800) / 10,
			genres: simTVGenres[int(h>>8)%len(simTVGenres)]})
	}
	return out
}

// simOn reports whether a title streams on a provider in a region.
func simOn(t simTitle, provider int64, region string) bool {
	i := slices.IndexFunc(simulatedProviders, func(p struct {
		id      int64
		name    string
		regions string
	}) bool {
		return p.id == provider
	})
	if i < 0 || (simulatedProviders[i].regions != "" && !strings.Contains(simulatedProviders[i].regions, region)) {
		return false
	}
	h := simHash(t.media, t.title, strconv.FormatInt(provider, 10))
	return h%3 == 0
}

func (t simTitle) row() map[string]any {
	r := map[string]any{"id": t.id, "vote_average": t.rating, "vote_count": t.votes, "popularity": t.popularity,
		"genre_ids": t.genres, "original_language": "en", "adult": false, "media_type": t.media}
	if t.media == "movie" {
		r["title"], r["release_date"] = t.title, t.date
	} else {
		r["name"], r["first_air_date"] = t.title, t.date
	}
	return r
}

func simPage(w http.ResponseWriter, r *http.Request, list []simTitle) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const size = 20
	total := (len(list) + size - 1) / size
	rows := []map[string]any{}
	for _, t := range list[min((page-1)*size, len(list)):min(page*size, len(list))] {
		rows = append(rows, t.row())
	}
	writeSimJSON(w, map[string]any{"page": page, "total_pages": total, "total_results": len(list), "results": rows})
}

func writeSimJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func intsParam(v, sep string) []int64 {
	var out []int64
	for _, p := range strings.Split(v, sep) {
		if n, err := strconv.ParseInt(p, 10, 64); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// SimulatedTMDB serves the simulator's endpoints.
func SimulatedTMDB(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	if r.Method != http.MethodGet || len(parts) < 3 || parts[0] != "3" {
		http.NotFound(w, r)
		return
	}
	switch {
	case parts[1] == "trending" && len(parts) == 4 && (parts[2] == "movie" || parts[2] == "tv"):
		list := simCatalog(parts[2])
		list = slices.DeleteFunc(list, func(t simTitle) bool { return t.age < 0 })
		slices.SortStableFunc(list, func(a, b simTitle) int {
			return int(simHash(parts[3], b.title)%1000) - int(simHash(parts[3], a.title)%1000)
		})
		simPage(w, r, list)
	case (parts[1] == "movie" || parts[1] == "tv") && len(parts) == 3:
		list := simCatalog(parts[1])
		switch parts[2] {
		case "popular":
			list = slices.DeleteFunc(list, func(t simTitle) bool { return t.age < 0 })
			slices.SortStableFunc(list, func(a, b simTitle) int { return int(b.popularity*10 - a.popularity*10) })
		case "top_rated":
			list = slices.DeleteFunc(list, func(t simTitle) bool { return t.age < 0 })
			slices.SortStableFunc(list, func(a, b simTitle) int { return int(b.rating*10 - a.rating*10) })
		case "upcoming":
			list = slices.DeleteFunc(list, func(t simTitle) bool { return t.age >= 0 })
		case "now_playing", "airing_today", "on_the_air":
			list = slices.DeleteFunc(list, func(t simTitle) bool { return t.age < 0 || t.age > 400 })
		default:
			http.NotFound(w, r)
			return
		}
		simPage(w, r, list)
	case parts[1] == "discover" && len(parts) == 3 && (parts[2] == "movie" || parts[2] == "tv"):
		list := slices.DeleteFunc(simCatalog(parts[2]), func(t simTitle) bool { return t.age < 0 })
		providers, region := intsParam(q.Get("with_watch_providers"), "|"), q.Get("watch_region")
		genres, without := intsParam(q.Get("with_genres"), "|"), intsParam(q.Get("without_genres"), ",")
		minRating, _ := strconv.ParseFloat(q.Get("vote_average.gte"), 64)
		minVotes, _ := strconv.Atoi(q.Get("vote_count.gte"))
		has := func(t simTitle, ids []int64) bool {
			return slices.ContainsFunc(t.genres, func(g int) bool { return slices.Contains(ids, int64(g)) })
		}
		list = slices.DeleteFunc(list, func(t simTitle) bool {
			if len(providers) > 0 && !slices.ContainsFunc(providers, func(p int64) bool { return simOn(t, p, region) }) {
				return true
			}
			return (len(genres) > 0 && !has(t, genres)) || has(t, without) || t.rating < minRating || t.votes < minVotes
		})
		if strings.HasPrefix(q.Get("sort_by"), "vote_average") {
			slices.SortStableFunc(list, func(a, b simTitle) int { return int(b.rating*10 - a.rating*10) })
		} else {
			slices.SortStableFunc(list, func(a, b simTitle) int { return int(b.popularity*10 - a.popularity*10) })
		}
		simPage(w, r, list)
	case parts[1] == "list" && len(parts) == 3 && parts[2] == strconv.Itoa(SimulatedTMDBList):
		var rows []map[string]any
		for i, t := range append(simCatalog("movie"), simCatalog("tv")...) {
			if i%4 == 1 && t.age >= 0 {
				rows = append(rows, t.row())
			}
		}
		writeSimJSON(w, map[string]any{"id": SimulatedTMDBList, "name": "Forge staff picks (simulated)", "items": rows})
	case parts[1] == "watch" && len(parts) == 4 && parts[2] == "providers":
		region := q.Get("watch_region")
		rows := []map[string]any{}
		for i, p := range simulatedProviders {
			if p.regions == "" || strings.Contains(p.regions, region) {
				rows = append(rows, map[string]any{"provider_id": p.id, "provider_name": p.name, "display_priority": i})
			}
		}
		writeSimJSON(w, map[string]any{"results": rows})
	default:
		http.NotFound(w, r)
	}
}

type simTransport struct{}

func (simTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if r.URL.Host != strings.TrimPrefix(SimulatedTMDBEndpoint, "http://") {
		rec.WriteHeader(http.StatusForbidden)
	} else {
		SimulatedTMDB(rec, r)
	}
	res := rec.Result()
	res.Request = r
	body, _ := io.ReadAll(res.Body)
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

// SimulatedTMDBClient returns a TMDB client wired to the in-process
// simulator. It can reach nothing else.
func SimulatedTMDBClient() (*tmdb.Client, error) {
	return tmdb.New(SimulatedTMDBEndpoint, "simulated-token", tmdb.Options{Client: &http.Client{Transport: simTransport{}, Timeout: 5 * time.Second}, MinInterval: time.Millisecond})
}
